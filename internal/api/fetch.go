package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/Elven9/fetch-engine/internal/admission"
	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

// fetchResponse is the 200 body of POST /v1/fetch (api-server.md, Response).
type fetchResponse struct {
	RequestID string       `json:"request_id"`
	State     string       `json:"state"`
	Flags     []string     `json:"flags"`
	Backend   string       `json:"backend"`
	Target    targetJSON   `json:"target"`
	FinalURL  *string      `json:"final_url"` // null when failed
	Content   *contentJSON `json:"content"`
	Blob      *blobJSON    `json:"blob"`
	Error     *resultError `json:"error"`
}

type targetJSON struct {
	Class string `json:"class"`
	Code  int    `json:"code"`
}

type contentJSON struct {
	Type     string  `json:"type"`
	Size     int64   `json:"size"`
	SHA256   string  `json:"sha256"`
	Encoding *string `json:"encoding,omitempty"` // transient only
	Data     *string `json:"data,omitempty"`     // transient only
}

type blobJSON struct {
	Ref string `json:"ref"`
	URL string `json:"url"`
}

type resultError struct {
	Class   string `json:"class"`
	Message string `json:"message"`
}

func (s *Server) handleFetch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	in, apiErr := decodeFetchRequest(w, r)
	if apiErr != nil {
		writeError(w, apiErr)
		return
	}
	m, apiErr := parseMode(in.Mode)
	if apiErr != nil {
		writeError(w, apiErr)
		return
	}
	body, apiErr := decodeBody(in.Body, in.BodyEncoding)
	if apiErr != nil {
		writeError(w, apiErr)
		return
	}
	requestID := ulid.Make().String()

	task, err := s.admission.Build(admission.FetchRequest{
		RequestID: requestID,
		URL:       in.URL,
		Method:    in.Method,
		Header:    http.Header(in.Headers),
		Body:      body,
		Profile:   in.Profile,
	})
	if err != nil {
		writeError(w, s.admissionError(requestID, err))
		return
	}

	results, err := s.scheduler.Submit(ctx, task)
	if err != nil {
		s.writeSubmitError(w, requestID, err)
		return
	}
	res, ok := <-results
	if !ok {
		s.log.Error("scheduler closed the result channel without a result", "request_id", requestID)
		writeError(w, errInternal())
		return
	}

	if res.Err != nil {
		switch res.Err.Class {
		case executor.ClassShuttingDown:
			writeError(w, errShuttingDown())
			return
		case executor.ClassCanceled:
			s.abandon(w, requestID)
			return
		}
	}
	// The caller is gone or the drain cancelled the request: nothing is stored.
	if ctx.Err() != nil {
		s.abandon(w, requestID)
		return
	}
	if res.State == scheduler.StateDone && res.Content == nil {
		s.log.Error("done result without content", "request_id", requestID)
		writeError(w, errInternal())
		return
	}

	var ref string
	if m == modeStored && res.State == scheduler.StateDone {
		ref, err = s.store(ctx, requestID, in.URL, res)
		switch {
		case errors.Is(err, blob.ErrExists):
			writeError(w, &apiError{status: http.StatusConflict, code: codeAlreadyStored, msg: "the blob store already holds this object"})
			return
		case err != nil && ctx.Err() != nil:
			s.abandon(w, requestID)
			return
		case err != nil:
			s.log.Error("blob put failed", "request_id", requestID, "err", err)
			res = scheduler.FetchResult{
				RequestID: res.RequestID,
				State:     scheduler.StateFailed,
				Flags:     res.Flags,
				Backend:   res.Backend,
				Target:    res.Target,
				Err:       executor.NewError(executor.ClassStorageError, err.Error()),
			}
		}
	}

	writeJSON(w, http.StatusOK, buildResponse(requestID, m, res, ref))
}

// abandon handles a request whose context ended: during a drain it is a 503, otherwise the
// client is gone and nothing is written.
func (s *Server) abandon(w http.ResponseWriter, requestID string) {
	if s.drainCancelled() {
		s.log.Info("request cancelled by drain", "request_id", requestID)
		writeError(w, errShuttingDown())
		return
	}
	s.log.Info("client gone", "request_id", requestID)
}

func (s *Server) admissionError(requestID string, err error) *apiError {
	var ae *admission.Error
	if !errors.As(err, &ae) {
		s.log.Error("admission returned an unexpected error", "request_id", requestID, "err", err)
		return errInternal()
	}
	switch {
	case errors.Is(err, admission.ErrInvalidRequest):
		return &apiError{status: http.StatusBadRequest, code: codeInvalidRequest, msg: ae.Error(), field: ae.Field}
	case errors.Is(err, admission.ErrHostForbidden):
		return &apiError{status: http.StatusForbidden, code: codeHostForbidden, msg: ae.Error(), field: ae.Field}
	}
	s.log.Error("admission returned an unknown error code", "request_id", requestID, "err", err)
	return errInternal()
}

func (s *Server) writeSubmitError(w http.ResponseWriter, requestID string, err error) {
	switch {
	case errors.Is(err, scheduler.ErrQueueFull):
		retryAfter := time.Second
		var qf *scheduler.QueueFullError
		if errors.As(err, &qf) && qf.RetryAfter > retryAfter {
			retryAfter = qf.RetryAfter
		}
		w.Header().Set("Retry-After", strconv.FormatInt(int64(math.Ceil(retryAfter.Seconds())), 10))
		writeError(w, &apiError{status: http.StatusTooManyRequests, code: codeQueueFull, msg: "the queue is full, retry later"})
	case errors.Is(err, scheduler.ErrClosed):
		writeError(w, errShuttingDown())
	default:
		s.log.Error("scheduler submit failed", "request_id", requestID, "err", err)
		writeError(w, errInternal())
	}
}

// store writes a done result to the blob store. An error other than ErrExists is retried once.
func (s *Server) store(ctx context.Context, requestID, url string, res scheduler.FetchResult) (string, error) {
	put := func() (string, error) {
		return s.blobs.Put(ctx, blob.PutRequest{
			Key:         requestID,
			Version:     1,
			Data:        bytes.NewReader(res.Content.Data),
			ContentType: res.Content.Type,
			SHA256:      res.Content.SHA256,
			Labels: map[string]string{
				"url":         url,
				"final_url":   res.FinalURL,
				"backend":     string(res.Backend),
				"target_code": strconv.Itoa(res.Target.Code),
			},
		})
	}
	ref, err := put()
	if err == nil || errors.Is(err, blob.ErrExists) || ctx.Err() != nil {
		return ref, err
	}
	s.log.Warn("blob put failed, retrying once", "request_id", requestID, "err", err)
	return put()
}

func buildResponse(requestID string, m mode, res scheduler.FetchResult, ref string) fetchResponse {
	out := fetchResponse{
		RequestID: requestID,
		State:     string(res.State),
		Flags:     make([]string, 0, len(res.Flags)),
		Backend:   string(res.Backend),
		Target:    targetJSON{Class: string(res.Target.Class), Code: res.Target.Code},
	}
	for _, f := range res.Flags {
		out.Flags = append(out.Flags, string(f))
	}
	if res.State != scheduler.StateDone {
		if res.Err != nil {
			out.Error = &resultError{Class: string(res.Err.Class), Message: res.Err.Message}
		}
		return out
	}
	finalURL := res.FinalURL
	out.FinalURL = &finalURL
	c := res.Content
	out.Content = &contentJSON{Type: c.Type, Size: c.Size, SHA256: c.SHA256}
	switch m {
	case modeTransient:
		enc, data := "base64", base64.StdEncoding.EncodeToString(c.Data)
		if c.Text {
			enc, data = "utf8", string(c.Data)
		}
		out.Content.Encoding, out.Content.Data = &enc, &data
	case modeStored:
		out.Blob = &blobJSON{Ref: ref, URL: "/v1/blobs/" + ref}
	}
	return out
}
