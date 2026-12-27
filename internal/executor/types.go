// Package executor runs one attempt of one task through a backend and reports the facts as an
// AttemptResult (executor.md).
package executor

import (
	"context"
	"net/http"
	"time"

	"github.com/Elven9/fetch-engine/internal/profile"
)

type BackendKind string

const (
	BackendReader BackendKind = "reader"
	BackendHTTP   BackendKind = "http"
)

type CostClass string

const (
	CostHTTP  CostClass = "http"
	CostLight CostClass = "light"
	CostHeavy CostClass = "heavy"
)

// Task is one attempt's worth of work. Built by admission.Build, immutable.
// A retry is a new Task from Next(): same request, Attempt+1.
type Task struct {
	RequestID string // from the API handler, the same on every attempt
	Attempt   int    // 1 for the first try
	URL       string // normalized
	Method    string
	Header    http.Header      // HTTP backend only
	Body      []byte           // HTTP backend only
	Backend   BackendKind      // reader | http
	Cost      CostClass        // http | light | heavy (read by the Scheduler)
	PacingKey string           // read by the Scheduler
	Profile   *profile.Profile // loaded once at startup, never changed
}

// Next returns the retry of t: the same task with Attempt+1.
func (t Task) Next() Task {
	t.Attempt++
	return t
}

// Lease is the slot the Scheduler granted. Release is idempotent.
type Lease interface{ Release() }

// AttemptResult is the facts of one attempt. The Scheduler builds its FetchResult from the last
// one.
type AttemptResult struct {
	RequestID      string
	Attempt        int
	Backend        BackendKind
	Target         TargetStatus
	FinalURL       string
	Content        *Content      // nil when Err is set
	Err            *Error        // nil when the backend returned a response
	SessionExpired bool          // Target.Code is 401/403, or FinalURL matches session.login_url
	RetryAfter     time.Duration // the target's Retry-After (HTTP backend only); 0 = not given
	Duration       time.Duration
}

type TargetClass string

const (
	TargetUnknown     TargetClass = "unknown"
	TargetOK          TargetClass = "ok"
	TargetClientError TargetClass = "client_error"
	TargetServerError TargetClass = "server_error"
)

type TargetStatus struct {
	Class TargetClass // unknown | ok | client_error | server_error
	Code  int         // exact status; 0 when unknown (Reader 2xx/3xx)
}

// TargetFromCode classifies an exact target status code: 4xx client_error, 5xx server_error,
// anything else ok (Reader reports codes below 200 as errors too; callers handle that).
func TargetFromCode(code int) TargetStatus {
	switch {
	case code >= 400 && code < 500:
		return TargetStatus{Class: TargetClientError, Code: code}
	case code >= 500:
		return TargetStatus{Class: TargetServerError, Code: code}
	default:
		return TargetStatus{Class: TargetOK, Code: code}
	}
}

type Content struct {
	Type   string // media type; text types always carry charset=utf-8
	Text   bool   // true: Data is UTF-8 text (API encoding utf8); false: binary (base64)
	Size   int64  // len(Data)
	SHA256 string // hex digest of Data
	Data   []byte // after transcoding
}

// Class is an error class. The names are used in retry.on and in API responses.
type Class string

const (
	ClassBackendUnavailable Class = "backend_unavailable"
	ClassTargetUnreachable  Class = "target_unreachable"
	ClassTargetTimeout      Class = "target_timeout"
	ClassTargetForbidden    Class = "target_forbidden"
	ClassBodyTooLarge       Class = "body_too_large"
	ClassReaderContract     Class = "reader_contract"
	ClassCanceled           Class = "canceled"
	ClassInternal           Class = "internal"
	// Added by the Scheduler (scheduler.md).
	ClassShuttingDown Class = "shutting_down"
	// Added by the API handler (api-server.md).
	ClassStorageError Class = "storage_error"
)

// Error is a fact about what went wrong in one attempt. It implements error.
type Error struct {
	Class   Class
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return string(e.Class)
	}
	return string(e.Class) + ": " + e.Message
}

// NewError returns an *Error of class c.
func NewError(c Class, msg string) *Error { return &Error{Class: c, Message: msg} }

// Backend is one low-level engine.
type Backend interface {
	Kind() BackendKind
	Fetch(ctx context.Context, req Request) (Response, error) // error is always *Error
}

// ReaderOptions are the profile's Reader options.
type ReaderOptions = profile.ReaderOptions

// HTTPOptions are the profile's HTTP backend options.
type HTTPOptions = profile.HTTPOptions

type Request struct {
	RequestID string // the task's request ID, for request-scoped log lines
	URL       string
	Method    string
	Header    http.Header
	Body      []byte
	Identity  ResolvedIdentity
	Reader    *ReaderOptions // reader backend: from the profile
	HTTP      *HTTPOptions   // http backend: timeouts, max body, redirects
}

type Response struct {
	Target      TargetStatus
	FinalURL    string
	ContentType string
	Body        []byte        // fully read, within max_body
	RetryAfter  time.Duration // http backend only
}

// IdentityProvider is built once at startup. Lookups never fail at runtime.
type IdentityProvider interface {
	Identity(name string) ResolvedIdentity
}

// ResolvedIdentity is a profile identity with its secret:// references resolved.
type ResolvedIdentity struct {
	Name      string
	Cookies   []*http.Cookie
	Headers   http.Header
	UserAgent string
	Locale    string
	ProxyURL  string
}
