package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/scheduler"
)

func TestMissingBearerTokenIsUnauthorized(t *testing.T) {
	h := newHarness("s3cret")

	rec := h.fetch(simpleFetch)

	wantError(t, rec, http.StatusUnauthorized, codeUnauthorized, "")
	if rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Errorf("WWW-Authenticate = %q", rec.Header().Get("WWW-Authenticate"))
	}
	if len(h.adm.reqs) != 0 {
		t.Error("an unauthenticated request reached admission")
	}
}

func TestWrongBearerTokenIsUnauthorized(t *testing.T) {
	h := newHarness("s3cret")

	rec := h.do(http.MethodGet, "/v1/blobs/x", "", http.Header{"Authorization": {"Bearer nope"}})

	wantError(t, rec, http.StatusUnauthorized, codeUnauthorized, "")
}

func TestValidBearerTokenIsAccepted(t *testing.T) {
	h := newHarness("s3cret")

	rec := h.do(http.MethodPost, "/v1/fetch", simpleFetch, http.Header{"Authorization": {"Bearer s3cret"}})

	if rec.Code != http.StatusOK {
		t.Errorf("status %d; body %s", rec.Code, rec.Body)
	}
}

func TestNoConfiguredTokenAllowsEveryRequest(t *testing.T) {
	h := newHarness("")

	if rec := h.fetch(simpleFetch); rec.Code != http.StatusOK {
		t.Errorf("status %d; body %s", rec.Code, rec.Body)
	}
}

func TestHTTPServerHasReadHeaderTimeoutAndNoWriteTimeout(t *testing.T) {
	s := newHarness("").srv

	if s.http.ReadHeaderTimeout <= 0 || s.http.WriteTimeout != 0 {
		t.Errorf("ReadHeaderTimeout %v, WriteTimeout %v", s.http.ReadHeaderTimeout, s.http.WriteTimeout)
	}
}

// serve runs h's server on a loopback listener and returns its base URL.
func serve(t *testing.T, h *harness) (string, <-chan error) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- h.srv.Serve(l) }()
	t.Cleanup(func() { _ = h.srv.http.Close() })
	return "http://" + l.Addr().String(), served
}

type clientResult struct {
	status int
	body   string
	err    error
}

func postAsync(base, body string) <-chan clientResult {
	out := make(chan clientResult, 1)
	go func() {
		resp, err := http.Post(base+"/v1/fetch", "application/json", strings.NewReader(body))
		if err != nil {
			out <- clientResult{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		out <- clientResult{status: resp.StatusCode, body: string(b), err: err}
	}()
	return out
}

func waitDraining(t *testing.T, s *Server) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !s.isDraining() {
		if time.Now().After(deadline) {
			t.Fatal("server never started draining")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestInFlightRequestFinishesDuringDrain(t *testing.T) {
	h := newHarness("")
	started, release := make(chan struct{}), make(chan struct{})
	h.sched.submit = blocksUntilCanceled(started, release, doneResult(textContent("ok")))
	base, served := serve(t, h)
	resp := postAsync(base, simpleFetch)
	<-started

	shutdown := make(chan error, 1)
	go func() { shutdown <- h.srv.Shutdown(context.Background()) }()
	waitDraining(t, h.srv)
	close(release)

	r := <-resp
	if r.err != nil || r.status != http.StatusOK || !strings.Contains(r.body, `"state":"done"`) {
		t.Errorf("in-flight request got %+v, want 200 done", r)
	}
	if err := <-shutdown; err != nil {
		t.Errorf("Shutdown = %v, want nil", err)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve = %v, want nil", err)
	}
}

func TestNewRequestDuringDrainIs503(t *testing.T) {
	h := newHarness("")
	started, release := make(chan struct{}), make(chan struct{})
	h.sched.submit = blocksUntilCanceled(started, release, doneResult(textContent("ok")))
	inflight := make(chan struct{})
	go func() {
		defer close(inflight)
		h.srv.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/fetch", strings.NewReader(simpleFetch)))
	}()
	<-started
	shutdown := make(chan error, 1)
	go func() { shutdown <- h.srv.Shutdown(context.Background()) }()
	waitDraining(t, h.srv)

	rec := h.fetch(simpleFetch)

	wantError(t, rec, http.StatusServiceUnavailable, codeShuttingDown, "")
	close(release)
	<-inflight
	if err := <-shutdown; err != nil {
		t.Errorf("Shutdown = %v", err)
	}
}

func TestRequestsLeftAfterDrainTimeoutGet503(t *testing.T) {
	h := newHarness("")
	started := make(chan struct{})
	h.sched.submit = blocksUntilCanceled(started, nil, scheduler.FetchResult{})
	base, _ := serve(t, h)
	resp := postAsync(base, `{"url":"https://example.com/","mode":"stored"}`)
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := h.srv.Shutdown(ctx)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown = %v, want DeadlineExceeded", err)
	}
	r := <-resp
	if r.err != nil || r.status != http.StatusServiceUnavailable || !strings.Contains(r.body, codeShuttingDown) {
		t.Errorf("cancelled request got %+v, want 503 shutting_down", r)
	}
	if h.store.putCount() != 0 {
		t.Error("a cancelled request stored a blob")
	}
}

func TestShutdownStopsAcceptingConnections(t *testing.T) {
	h := newHarness("")
	base, served := serve(t, h)
	if r := <-postAsync(base, simpleFetch); r.status != http.StatusOK {
		t.Fatalf("before shutdown: %+v", r)
	}

	if err := h.srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown = %v", err)
	}

	if err := <-served; err != nil {
		t.Errorf("Serve = %v, want nil", err)
	}
	if r := <-postAsync(base, simpleFetch); r.err == nil {
		t.Errorf("request after shutdown got %+v, want a connection error", r)
	}
}
