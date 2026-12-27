// Package api is the engine's HTTP entry point (api-server.md). It turns HTTP requests into
// calls on Admission and the Scheduler, waits for the result, writes stored results to the blob
// store and streams stored blobs back. It holds no state of its own and makes no policy
// decisions.
package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Elven9/fetch-engine/internal/admission"
	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

// Admission builds a task from an API request (admission.md).
type Admission interface {
	Build(req admission.FetchRequest) (executor.Task, error)
}

// Config holds the server's collaborators.
type Config struct {
	Admission Admission
	Scheduler scheduler.Scheduler
	Blobs     blob.Store
	Token     string       // optional static bearer token; "" = no authentication
	Logger    *slog.Logger // nil = discard
	Observer  Observer     // nil = NopObserver
}

// Route patterns.
const (
	patternFetch    = "POST /v1/fetch"
	patternBlob     = "GET /v1/blobs/{ref}"
	patternBlobMeta = "GET /v1/blobs/{ref}/meta"
)

const (
	readHeaderTimeout = 10 * time.Second
	// cancelGrace bounds how long Shutdown waits, after cancelling the remaining requests, for
	// their handlers to write the 503 and return.
	cancelGrace = 5 * time.Second
)

// Server is the API server. Create it with New.
type Server struct {
	admission Admission
	scheduler scheduler.Scheduler
	blobs     blob.Store
	token     string
	log       *slog.Logger
	obs       Observer

	mux     *http.ServeMux
	handler http.Handler
	http    *http.Server

	// base is the parent of every request context the server hands to its routes. Cancelling it
	// is how the drain cancels the requests still running when the drain timeout ends.
	base       context.Context
	cancelBase context.CancelFunc

	mu       sync.Mutex
	inflight int
	draining bool
	drained  chan struct{} // closed when draining and no request is in flight

	cancelGrace time.Duration
}

// New returns a server for cfg. Call Serve to listen, or mount Handler yourself.
func New(cfg Config) *Server {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	obs := cfg.Observer
	if obs == nil {
		obs = NopObserver{}
	}
	base, cancel := context.WithCancel(context.Background())
	s := &Server{
		admission:   cfg.Admission,
		scheduler:   cfg.Scheduler,
		blobs:       cfg.Blobs,
		token:       cfg.Token,
		log:         logger,
		obs:         obs,
		base:        base,
		cancelBase:  cancel,
		cancelGrace: cancelGrace,
	}

	s.mux = http.NewServeMux()
	s.mux.HandleFunc(patternFetch, s.handleFetch)
	s.mux.HandleFunc(patternBlob, s.handleBlob)
	s.mux.HandleFunc(patternBlobMeta, s.handleBlobMeta)

	s.handler = s.observe(s.track(s.recover(s.auth(s.mux))))
	s.http = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: readHeaderTimeout,
		// No WriteTimeout: a long queue wait is legitimate (api-server.md, Server timeouts).
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
	return s
}

// Handler returns the server's HTTP handler, with observation, authentication, panic recovery
// and drain tracking applied.
func (s *Server) Handler() http.Handler { return s.handler }

// Serve accepts connections on l until Shutdown is called. It returns nil after Shutdown has
// started; the caller must then wait for Shutdown to return.
func (s *Server) Serve(l net.Listener) error {
	err := s.http.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown drains the server. It stops accepting new requests (new requests get 503
// shutting_down), lets in-flight requests finish until ctx ends, then cancels the rest, which
// get 503 shutting_down. It returns ctx.Err() when the drain timed out, else nil.
func (s *Server) Shutdown(ctx context.Context) error {
	drained := s.beginDrain()

	// Close the listeners now; wait for the connections only after the handlers are done.
	connCtx, stopConns := context.WithCancel(context.Background())
	defer stopConns()
	httpDone := make(chan error, 1)
	go func() { httpDone <- s.http.Shutdown(connCtx) }()

	var drainErr error
	select {
	case <-drained:
	case <-ctx.Done():
		drainErr = ctx.Err()
		s.log.Warn("drain timeout reached, cancelling in-flight requests")
		s.cancelBase()
		if !waitFor(drained, s.cancelGrace) {
			s.log.Error("in-flight requests did not return after cancellation")
		}
	}

	t := time.NewTimer(s.cancelGrace)
	defer t.Stop()
	select {
	case err := <-httpDone:
		if err != nil && drainErr == nil {
			drainErr = err
		}
	case <-t.C:
		stopConns()
		<-httpDone
		if err := s.http.Close(); err != nil && drainErr == nil {
			drainErr = err
		}
	}
	s.cancelBase()
	return drainErr
}

func waitFor(ch <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
		return false
	}
}

// beginDrain switches the server to draining and returns a channel closed when no request is
// in flight any more.
func (s *Server) beginDrain() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.draining {
		s.draining = true
		s.drained = make(chan struct{})
		if s.inflight == 0 {
			close(s.drained)
		}
	}
	return s.drained
}

func (s *Server) isDraining() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.draining
}

// enter registers a request. It returns false when the server is draining.
func (s *Server) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return false
	}
	s.inflight++
	return true
}

func (s *Server) leave() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inflight--
	if s.draining && s.inflight == 0 {
		close(s.drained)
	}
}

// drainCancelled reports whether the drain cancelled the remaining requests.
func (s *Server) drainCancelled() bool { return s.base.Err() != nil }

// track refuses new requests during a drain, counts in-flight requests, and gives each request
// a context that ends on client disconnect or when the drain cancels the remaining requests.
func (s *Server) track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.enter() {
			if s.routeOf(r) == RouteFetch {
				// A fetch refused by the drain is counted at the door like one Submit refused.
				s.refuse(w, refusal{err: errShuttingDown()})
				return
			}
			writeError(w, errShuttingDown())
			return
		}
		defer s.leave()

		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(s.base, cancel)
		defer stop()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// recover turns a panic in a handler into a 500 internal.
func (s *Server) recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			s.log.Error("panic in handler", "method", r.Method, "path", r.URL.Path, "panic", v)
			writeError(w, errInternal())
		}()
		next.ServeHTTP(w, r)
	})
}

// auth checks the bearer token when one is configured.
func (s *Server) auth(next http.Handler) http.Handler {
	if s.token == "" {
		return next
	}
	want := []byte(s.token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, &apiError{status: http.StatusUnauthorized, code: codeUnauthorized, msg: "missing or invalid bearer token"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
