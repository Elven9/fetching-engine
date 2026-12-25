package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// maxRequestBody caps the POST /v1/fetch payload (api-server.md, Limits).
const maxRequestBody = 1 << 20

type mode string

const (
	modeTransient mode = "transient"
	modeStored    mode = "stored"
)

// fetchRequest is the POST /v1/fetch body.
type fetchRequest struct {
	URL          string    `json:"url"`
	Method       string    `json:"method"`
	Headers      headerMap `json:"headers"`
	Body         string    `json:"body"`
	BodyEncoding string    `json:"body_encoding"`
	Profile      string    `json:"profile"`
	Mode         string    `json:"mode"`
}

// headerMap accepts header values as a string or an array of strings:
// {"Accept": "text/csv", "X-Tag": ["a", "b"]}.
type headerMap http.Header

// fieldError is a decoding error that belongs to one request field.
type fieldError struct{ field, msg string }

func (e *fieldError) Error() string { return e.field + ": " + e.msg }

func (h *headerMap) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return &fieldError{"headers", "must be an object of strings or string arrays"}
	}
	out := http.Header{}
	for name, v := range raw {
		var one string
		if string(v) != "null" && json.Unmarshal(v, &one) == nil {
			out.Add(name, one)
			continue
		}
		var many []string
		if string(v) == "null" || json.Unmarshal(v, &many) != nil {
			return &fieldError{"headers", fmt.Sprintf("%q must be a string or an array of strings", name)}
		}
		for _, x := range many {
			out.Add(name, x)
		}
	}
	*h = headerMap(out)
	return nil
}

// decodeFetchRequest reads the body strictly: at most maxRequestBody bytes, one JSON object,
// no unknown fields, no trailing data.
func decodeFetchRequest(w http.ResponseWriter, r *http.Request) (fetchRequest, *apiError) {
	var req fetchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, decodeError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return req, invalidRequest("", "request body must be a single JSON object")
		}
		return req, decodeError(err)
	}
	return req, nil
}

func decodeError(err error) *apiError {
	var (
		tooLarge *http.MaxBytesError
		syntax   *json.SyntaxError
		typeErr  *json.UnmarshalTypeError
		fieldErr *fieldError
	)
	switch {
	case errors.As(err, &tooLarge):
		return invalidRequest("", "request body exceeds 1 MB")
	case errors.Is(err, io.EOF):
		return invalidRequest("", "request body is empty")
	case errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &syntax):
		return invalidRequest("", "malformed JSON")
	case errors.As(err, &fieldErr):
		return invalidRequest(fieldErr.field, fieldErr.msg)
	case errors.As(err, &typeErr):
		if typeErr.Field != "" {
			return invalidRequest(typeErr.Field, "must be a "+typeErr.Type.String())
		}
		return invalidRequest("", "request body must be a JSON object")
	}
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		if unq, uerr := strconv.Unquote(name); uerr == nil {
			name = unq
		}
		return invalidRequest(name, "unknown field")
	}
	return invalidRequest("", "malformed JSON")
}

// parseMode checks mode: "" and transient mean transient; versioned is reserved.
func parseMode(s string) (mode, *apiError) {
	switch s {
	case "", string(modeTransient):
		return modeTransient, nil
	case string(modeStored):
		return modeStored, nil
	}
	return "", &apiError{
		status: http.StatusBadRequest,
		code:   codeModeNotSupported,
		msg:    fmt.Sprintf("mode: %q is not supported (transient | stored)", s),
		field:  "mode",
	}
}

// decodeBody turns body/body_encoding into bytes. A missing body is nil.
func decodeBody(body, encoding string) ([]byte, *apiError) {
	switch encoding {
	case "", "utf8":
		if body == "" {
			return nil, nil
		}
		return []byte(body), nil
	case "base64":
		b, err := base64.StdEncoding.DecodeString(body)
		if err != nil {
			return nil, invalidRequest("body", "invalid base64")
		}
		if len(b) == 0 {
			return nil, nil
		}
		return b, nil
	}
	return nil, invalidRequest("body_encoding", fmt.Sprintf("%q is not supported (utf8 | base64)", encoding))
}
