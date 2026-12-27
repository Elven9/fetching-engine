package api

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

// Observer receives the API handler's events for metrics (metrics.md, Observer Interfaces).
// Methods must not block, do I/O or call back into the server.
type Observer interface {
	// HTTPRequest is called once per API request, after the response is written. Status is
	// StatusClientGone when the client disconnected before a response.
	HTTPRequest(route Route, status int, d time.Duration)
	// Admitted is called once per POST /v1/fetch that reaches the handler.
	Admitted(o AdmissionOutcome)
	// FetchFinished is called once per accepted request, when its final result is known
	// (after the blob write).
	FetchFinished(o FetchOutcome)
	// BlobOp is called after each blob store call.
	BlobOp(op BlobOp, result BlobResult, bytes int64)
}

// StatusClientGone is the status reported for a client that disconnected before a response.
const StatusClientGone = 499

// Route is the API route of a request.
type Route string

const (
	RouteFetch    Route = "fetch"     // POST /v1/fetch
	RouteBlob     Route = "blob"      // GET /v1/blobs/{ref}
	RouteBlobMeta Route = "blob_meta" // GET /v1/blobs/{ref}/meta
	RouteOther    Route = "other"     // anything no route matched
)

// AdmissionResult is what happened to a fetch request at the door.
type AdmissionResult string

const (
	AdmissionAccepted         AdmissionResult = "accepted"
	AdmissionInvalidRequest   AdmissionResult = "invalid_request"
	AdmissionModeNotSupported AdmissionResult = "mode_not_supported"
	AdmissionHostForbidden    AdmissionResult = "host_forbidden"
	AdmissionQueueFull        AdmissionResult = "queue_full"
	AdmissionShuttingDown     AdmissionResult = "shutting_down"
)

// AdmissionOutcome is one fetch request at the door.
type AdmissionOutcome struct {
	Result  AdmissionResult
	Backend executor.BackendKind // "" unless Admission built a task
	Cost    executor.CostClass   // "" unless Admission built a task
}

// FetchOutcome is the final result of one accepted request, as the caller sees it.
type FetchOutcome struct {
	Profile   string // task profile name; profile.DefaultName for the built-in defaults
	Backend   executor.BackendKind
	Cost      executor.CostClass
	State     scheduler.State // done | failed, as reported to the caller
	Reason    string          // ok | target_error | error class (incl. storage_error, canceled, shutting_down)
	Flags     []scheduler.Flag
	Attempts  int
	QueueWait time.Duration // FetchResult.QueueWait
	Duration  time.Duration // Submit → final result, including the blob write
}

// BlobOp is a blob store call.
type BlobOp string

const (
	BlobPut  BlobOp = "put"
	BlobGet  BlobOp = "get"
	BlobMeta BlobOp = "meta"
)

// BlobResult is the result of a blob store call.
type BlobResult string

const (
	BlobOK         BlobResult = "ok"
	BlobExists     BlobResult = "exists"
	BlobNotFound   BlobResult = "not_found"
	BlobInvalidRef BlobResult = "invalid_ref"
	BlobChecksum   BlobResult = "checksum"
	BlobTooLarge   BlobResult = "too_large"
	BlobError      BlobResult = "error"
)

// NopObserver ignores every event. It is used when Config.Observer is nil.
type NopObserver struct{}

var _ Observer = NopObserver{}

func (NopObserver) HTTPRequest(Route, int, time.Duration) {}
func (NopObserver) Admitted(AdmissionOutcome)             {}
func (NopObserver) FetchFinished(FetchOutcome)            {}
func (NopObserver) BlobOp(BlobOp, BlobResult, int64)      {}

// blobResult maps a blob store error to its BlobResult.
func blobResult(err error) BlobResult {
	switch {
	case err == nil:
		return BlobOK
	case errors.Is(err, blob.ErrExists):
		return BlobExists
	case errors.Is(err, blob.ErrNotFound):
		return BlobNotFound
	case errors.Is(err, blob.ErrInvalidRef):
		return BlobInvalidRef
	case errors.Is(err, blob.ErrChecksum):
		return BlobChecksum
	case errors.Is(err, blob.ErrTooLarge):
		return BlobTooLarge
	default:
		return BlobError
	}
}

// routeOf returns the route whose pattern matches r; RouteOther when none does.
func (s *Server) routeOf(r *http.Request) Route {
	_, pattern := s.mux.Handler(r)
	switch pattern {
	case patternFetch:
		return RouteFetch
	case patternBlob:
		return RouteBlob
	case patternBlobMeta:
		return RouteBlobMeta
	default:
		return RouteOther
	}
}

// observe reports every request to the observer once its handler has returned.
func (s *Server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		route := s.routeOf(r)
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			status := sw.status
			if status == 0 {
				status = StatusClientGone
			}
			s.obs.HTTPRequest(route, status, time.Since(start))
		}()
		next.ServeHTTP(sw, r)
	})
}

// statusWriter records the status of the response written through it; 0 = nothing written.
// It forwards Flush and ReadFrom so streaming and sendfile keep working, and Unwrap for
// http.ResponseController.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) ReadFrom(r io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(w.ResponseWriter, r)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		if w.status == 0 {
			w.status = http.StatusOK
		}
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
