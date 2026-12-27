package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/Elven9/fetch-engine/internal/admission"
	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/redact"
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
	// Made before decoding so that every refusal line carries it too.
	requestID := ulid.Make().String()

	in, apiErr := decodeFetchRequest(w, r)
	if apiErr != nil {
		s.refuse(w, refusal{requestID: requestID, err: apiErr})
		return
	}
	m, apiErr := parseMode(in.Mode)
	if apiErr != nil {
		s.refuse(w, refusal{requestID: requestID, url: in.URL, err: apiErr})
		return
	}
	body, apiErr := decodeBody(in.Body, in.BodyEncoding)
	if apiErr != nil {
		s.refuse(w, refusal{requestID: requestID, url: in.URL, err: apiErr})
		return
	}

	task, err := s.admission.Build(admission.FetchRequest{
		RequestID: requestID,
		URL:       in.URL,
		Method:    in.Method,
		Header:    http.Header(in.Headers),
		Body:      body,
		Profile:   in.Profile,
	})
	if err != nil {
		s.refuse(w, refusal{requestID: requestID, url: in.URL, err: s.admissionError(requestID, err)})
		return
	}

	sum := fetchSummary{requestID: requestID, url: in.URL, mode: m, task: task, start: time.Now()}
	results, err := s.scheduler.Submit(ctx, task)
	if err != nil {
		s.refuse(w, s.submitRefusal(w, sum, err))
		return
	}
	s.obs.Admitted(AdmissionOutcome{Result: AdmissionAccepted, Backend: task.Backend, Cost: task.Cost})

	res, ok := <-results
	if !ok {
		s.log.Error("scheduler closed the result channel without a result", "request_id", requestID)
		writeError(w, errInternal())
		s.finish(sum, http.StatusInternalServerError, asFailed(scheduler.FetchResult{}, executor.ClassInternal, "no result"))
		return
	}

	if res.Err != nil {
		switch res.Err.Class {
		case executor.ClassShuttingDown:
			writeError(w, errShuttingDown())
			s.finish(sum, http.StatusServiceUnavailable, res)
			return
		case executor.ClassCanceled:
			s.abandon(w, sum, res)
			return
		}
	}
	// The caller is gone or the drain cancelled the request: nothing is stored.
	if ctx.Err() != nil {
		s.abandon(w, sum, res)
		return
	}
	if res.State == scheduler.StateDone && res.Content == nil {
		s.log.Error("done result without content", "request_id", requestID)
		writeError(w, errInternal())
		s.finish(sum, http.StatusInternalServerError, asFailed(res, executor.ClassInternal, "done result without content"))
		return
	}

	var ref string
	if m == modeStored && res.State == scheduler.StateDone {
		ref, err = s.store(ctx, requestID, in.URL, res)
		switch {
		case errors.Is(err, blob.ErrExists):
			writeError(w, &apiError{status: http.StatusConflict, code: codeAlreadyStored, msg: "the blob store already holds this object"})
			s.finish(sum, http.StatusConflict, asFailed(res, executor.ClassStorageError, err.Error()))
			return
		case err != nil && ctx.Err() != nil:
			s.abandon(w, sum, res)
			return
		case err != nil:
			s.log.Error("blob put failed", "request_id", requestID, "error", err)
			res = asFailed(res, executor.ClassStorageError, err.Error())
		}
	}

	writeJSON(w, http.StatusOK, buildResponse(requestID, m, res, ref))
	s.finish(sum, http.StatusOK, res)
}

// asFailed returns res as a failed result of class c, keeping its flags, backend, target and
// attempt facts.
func asFailed(res scheduler.FetchResult, c executor.Class, msg string) scheduler.FetchResult {
	res.State = scheduler.StateFailed
	res.FinalURL = ""
	res.Content = nil
	res.Err = executor.NewError(c, msg)
	return res
}

// abandon handles a request whose context ended: during a drain it is a 503, otherwise the
// client is gone and nothing is written.
func (s *Server) abandon(w http.ResponseWriter, sum fetchSummary, res scheduler.FetchResult) {
	if s.drainCancelled() {
		writeError(w, errShuttingDown())
		s.finish(sum, http.StatusServiceUnavailable, asFailed(res, executor.ClassShuttingDown, "the server is shutting down"))
		return
	}
	s.finish(sum, StatusClientGone, asFailed(res, executor.ClassCanceled, "client gone"))
}

// fetchSummary is what the handler knows about an accepted request besides its result.
type fetchSummary struct {
	requestID string
	url       string // as requested
	mode      mode
	task      executor.Task
	start     time.Time // just before Submit
}

// finish reports the final result of an accepted request, as the caller saw it with status,
// to the observer and as the request summary line (logging.md, Request Summary Line).
func (s *Server) finish(sum fetchSummary, status int, res scheduler.FetchResult) {
	name := profile.DefaultName
	if sum.task.Profile != nil {
		name = sum.task.Profile.Name
	}
	o := FetchOutcome{
		Profile:   name,
		Backend:   sum.task.Backend,
		Cost:      sum.task.Cost,
		State:     res.State,
		Reason:    reasonOf(res),
		Flags:     res.Flags,
		Attempts:  res.Attempts,
		QueueWait: res.QueueWait,
		Duration:  time.Since(sum.start),
	}
	s.obs.FetchFinished(o)

	host, path := redact.Target(sum.url)
	attrs := []slog.Attr{
		slog.String("request_id", sum.requestID),
		slog.String("host", host),
		slog.String("path", path),
		slog.String("method", sum.task.Method),
		slog.String("mode", string(sum.mode)),
		slog.String("profile", o.Profile),
		slog.String("backend", string(o.Backend)),
		slog.String("cost", string(o.Cost)),
		slog.Int("status", status),
		slog.String("state", string(o.State)),
		slog.String("reason", o.Reason),
	}
	if len(o.Flags) > 0 {
		flags := make([]string, len(o.Flags))
		for i, f := range o.Flags {
			flags[i] = string(f)
		}
		attrs = append(attrs, slog.Any("flags", flags))
	}
	attrs = append(attrs,
		slog.String("target_class", string(res.Target.Class)),
		slog.Int("target_code", res.Target.Code),
		slog.Int("attempts", o.Attempts),
		slog.Int64("queue_wait_ms", o.QueueWait.Milliseconds()),
		slog.Int64("duration_ms", o.Duration.Milliseconds()),
	)
	if res.State == scheduler.StateDone && res.Content != nil {
		attrs = append(attrs, slog.Int64("bytes", res.Content.Size))
	}
	s.log.LogAttrs(context.Background(), slog.LevelInfo, "fetch finished", attrs...)
}

// reasonOf is the result's reason label: ok or target_error when done, else the error class.
func reasonOf(res scheduler.FetchResult) string {
	if res.State == scheduler.StateDone {
		if slices.Contains(res.Flags, scheduler.FlagTargetError) {
			return "target_error"
		}
		return "ok"
	}
	if res.Err != nil {
		return string(res.Err.Class)
	}
	return string(executor.ClassInternal)
}

// refusal is a fetch request refused before it was accepted.
type refusal struct {
	requestID  string // "" when refused before one was assigned
	url        string // the requested URL; "" when the body did not decode
	err        *apiError
	outcome    AdmissionOutcome // Backend and Cost when Admission built a task
	retryAfter time.Duration    // queue_full only
}

// refusalResults maps the error codes of refusals to admission results. An internal error is
// not a refusal: it is logged where it happened and not counted at the door.
var refusalResults = map[string]AdmissionResult{
	codeInvalidRequest:   AdmissionInvalidRequest,
	codeModeNotSupported: AdmissionModeNotSupported,
	codeHostForbidden:    AdmissionHostForbidden,
	codeQueueFull:        AdmissionQueueFull,
	codeShuttingDown:     AdmissionShuttingDown,
}

// refuse writes rf's error, reports it to the observer and logs "fetch refused".
func (s *Server) refuse(w http.ResponseWriter, rf refusal) {
	writeError(w, rf.err)
	result, ok := refusalResults[rf.err.code]
	if !ok {
		return
	}
	rf.outcome.Result = result
	s.obs.Admitted(rf.outcome)

	var attrs []slog.Attr
	if rf.requestID != "" {
		attrs = append(attrs, slog.String("request_id", rf.requestID))
	}
	attrs = append(attrs, slog.Int("status", rf.err.status), slog.String("code", rf.err.code))
	if rf.err.field != "" {
		attrs = append(attrs, slog.String("field", rf.err.field))
	}
	if rf.url != "" {
		if host, path := redact.Target(rf.url); host != "" || path != "" {
			attrs = append(attrs, slog.String("host", host), slog.String("path", path))
		}
	}
	level := slog.LevelInfo
	if result == AdmissionQueueFull {
		level = slog.LevelWarn
		attrs = append(attrs, slog.Int64("retry_after_ms", rf.retryAfter.Milliseconds()))
	}
	s.log.LogAttrs(context.Background(), level, "fetch refused", attrs...)
}

func (s *Server) admissionError(requestID string, err error) *apiError {
	var ae *admission.Error
	if !errors.As(err, &ae) {
		s.log.Error("admission returned an unexpected error", "request_id", requestID, "error", err)
		return errInternal()
	}
	switch {
	case errors.Is(err, admission.ErrInvalidRequest):
		return &apiError{status: http.StatusBadRequest, code: codeInvalidRequest, msg: ae.Error(), field: ae.Field}
	case errors.Is(err, admission.ErrHostForbidden):
		return &apiError{status: http.StatusForbidden, code: codeHostForbidden, msg: ae.Error(), field: ae.Field}
	}
	s.log.Error("admission returned an unknown error code", "request_id", requestID, "error", err)
	return errInternal()
}

// submitRefusal turns a Submit error into a refusal. Queue full sets Retry-After on w.
func (s *Server) submitRefusal(w http.ResponseWriter, sum fetchSummary, err error) refusal {
	rf := refusal{
		requestID: sum.requestID,
		url:       sum.url,
		outcome:   AdmissionOutcome{Backend: sum.task.Backend, Cost: sum.task.Cost},
	}
	switch {
	case errors.Is(err, scheduler.ErrQueueFull):
		retryAfter := time.Second
		var qf *scheduler.QueueFullError
		if errors.As(err, &qf) && qf.RetryAfter > retryAfter {
			retryAfter = qf.RetryAfter
		}
		w.Header().Set("Retry-After", strconv.FormatInt(int64(math.Ceil(retryAfter.Seconds())), 10))
		rf.err = &apiError{status: http.StatusTooManyRequests, code: codeQueueFull, msg: "the queue is full, retry later"}
		rf.retryAfter = retryAfter
	case errors.Is(err, scheduler.ErrClosed):
		rf.err = errShuttingDown()
	default:
		s.log.Error("scheduler submit failed", "request_id", sum.requestID, "error", err)
		rf.err = errInternal()
	}
	return rf
}

// store writes a done result to the blob store. An error other than ErrExists is retried once.
func (s *Server) store(ctx context.Context, requestID, url string, res scheduler.FetchResult) (string, error) {
	put := func() (string, error) {
		ref, err := s.blobs.Put(ctx, blob.PutRequest{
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
		var written int64
		if err == nil {
			written = int64(len(res.Content.Data))
		}
		s.obs.BlobOp(BlobPut, blobResult(err), written)
		return ref, err
	}
	ref, err := put()
	if err == nil || errors.Is(err, blob.ErrExists) || ctx.Err() != nil {
		return ref, err
	}
	s.log.Warn("blob put failed, retrying once", "request_id", requestID, "error", err)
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
