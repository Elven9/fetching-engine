package api

import (
	"encoding/json"
	"net/http"
)

// Error codes (api-server.md, Errors). codeUnauthorized is not in the plan's table; it is the
// answer to a missing or wrong bearer token.
const (
	codeInvalidRequest   = "invalid_request"
	codeModeNotSupported = "mode_not_supported"
	codeHostForbidden    = "host_forbidden"
	codeBlobNotFound     = "blob_not_found"
	codeAlreadyStored    = "already_stored"
	codeQueueFull        = "queue_full"
	codeShuttingDown     = "shutting_down"
	codeInternal         = "internal"
	codeUnauthorized     = "unauthorized"
)

// apiError is a request the engine refused or could not finish.
type apiError struct {
	status int
	code   string
	msg    string
	field  string // details.field; "" = no details
}

func invalidRequest(field, msg string) *apiError {
	if field != "" {
		msg = field + ": " + msg
	}
	return &apiError{status: http.StatusBadRequest, code: codeInvalidRequest, msg: msg, field: field}
}

func errShuttingDown() *apiError {
	return &apiError{status: http.StatusServiceUnavailable, code: codeShuttingDown, msg: "the server is shutting down"}
}

func errInternal() *apiError {
	return &apiError{status: http.StatusInternalServerError, code: codeInternal, msg: "internal error"}
}

type errorBody struct {
	Error errorJSON `json:"error"`
}

type errorJSON struct {
	Code    string        `json:"code"`
	Message string        `json:"message"`
	Details *errorDetails `json:"details,omitempty"`
}

type errorDetails struct {
	Field string `json:"field"`
}

func writeError(w http.ResponseWriter, e *apiError) {
	body := errorBody{Error: errorJSON{Code: e.code, Message: e.msg}}
	if e.field != "" {
		body.Error.Details = &errorDetails{Field: e.field}
	}
	writeJSON(w, e.status, body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		b = []byte(`{"error":{"code":"internal","message":"internal error"}}`)
	}
	b = append(b, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b) // the client may be gone; nothing left to do
}
