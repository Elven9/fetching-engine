package ops_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Elven9/fetch-engine/internal/ops"
)

func serve(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func notDraining() bool { return false }

func TestHealthzIsOKWhileServing(t *testing.T) {
	rec := serve(ops.Handler(http.NotFoundHandler(), notDraining), http.MethodGet, "/healthz")
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Errorf("got %d %q, want 200 \"ok\"", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content type %q, want text/plain", ct)
	}
}

func TestHealthzIsUnavailableWhileDraining(t *testing.T) {
	var draining atomic.Bool
	h := ops.Handler(http.NotFoundHandler(), draining.Load)
	if rec := serve(h, http.MethodGet, "/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("before drain: got %d, want 200", rec.Code)
	}
	draining.Store(true)
	rec := serve(h, http.MethodGet, "/healthz")
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "draining" {
		t.Errorf("got %d %q, want 503 \"draining\"", rec.Code, rec.Body.String())
	}
}

func TestMetricsIsServedByTheMetricsHandler(t *testing.T) {
	metrics := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("fetch_engine_up 1\n"))
	})
	rec := serve(ops.Handler(metrics, notDraining), http.MethodGet, "/metrics")
	if rec.Code != http.StatusOK || rec.Body.String() != "fetch_engine_up 1\n" {
		t.Errorf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestUnknownPathIsNotFound(t *testing.T) {
	h := ops.Handler(http.NotFoundHandler(), notDraining)
	for _, path := range []string{"/", "/v1/fetch", "/metrics/x", "/healthz/"} {
		if rec := serve(h, http.MethodGet, path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: got %d, want 404", path, rec.Code)
		}
	}
}

func TestNonGETOnKnownPathIsMethodNotAllowed(t *testing.T) {
	h := ops.Handler(http.NotFoundHandler(), notDraining)
	for _, path := range []string{"/metrics", "/healthz"} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			rec := serve(h, method, path)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: got %d, want 405", method, path, rec.Code)
			}
			if allow := rec.Header().Get("Allow"); !strings.Contains(allow, http.MethodGet) {
				t.Errorf("%s %s: Allow %q, want it to list GET", method, path, allow)
			}
		}
	}
}
