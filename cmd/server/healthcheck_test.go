package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Elven9/fetch-engine/internal/app"
)

func envWith(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestHealthURLRewritesWildcardHostsToLoopback(t *testing.T) {
	for _, tc := range []struct{ addr, want string }{
		{":9464", "http://127.0.0.1:9464/healthz"},
		{"0.0.0.0:9464", "http://127.0.0.1:9464/healthz"},
		{"[::]:9464", "http://127.0.0.1:9464/healthz"},
		{"127.0.0.1:9464", "http://127.0.0.1:9464/healthz"},
		{"10.0.0.5:9000", "http://10.0.0.5:9000/healthz"},
		{"[::1]:9464", "http://[::1]:9464/healthz"},
		{"ops.internal:9464", "http://ops.internal:9464/healthz"},
	} {
		got, err := healthURL(tc.addr)
		if err != nil || got != tc.want {
			t.Errorf("healthURL(%q) = %q, %v; want %q", tc.addr, got, err, tc.want)
		}
	}
}

func TestHealthURLRejectsAddressWithoutPort(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", "127.0.0.1:", "localhost"} {
		if got, err := healthURL(addr); err == nil {
			t.Errorf("healthURL(%q) = %q, want an error", addr, got)
		}
	}
}

func statusServer(t *testing.T, code int, gotPath *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotPath != nil {
			*gotPath = r.Method + " " + r.URL.Path
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runHealthcheck(env map[string]string) (int, string) {
	var stderr bytes.Buffer
	code := healthcheck(envWith(env), &http.Client{Timeout: healthcheckTimeout}, &stderr)
	return code, stderr.String()
}

func TestHealthcheckExitsZeroOnOK(t *testing.T) {
	var got string
	srv := statusServer(t, http.StatusOK, &got)
	code, stderr := runHealthcheck(map[string]string{app.EnvOpsListen: srv.Listener.Addr().String()})
	if code != 0 {
		t.Errorf("exit %d (stderr %q), want 0", code, stderr)
	}
	if got != "GET /healthz" {
		t.Errorf("request %q, want GET /healthz", got)
	}
}

func TestHealthcheckReachesWildcardListenerOnLoopback(t *testing.T) {
	srv := statusServer(t, http.StatusOK, nil)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if code, stderr := runHealthcheck(map[string]string{app.EnvOpsListen: ":" + port}); code != 0 {
		t.Errorf("exit %d (stderr %q), want 0", code, stderr)
	}
}

func TestHealthcheckExitsOneWhenDraining(t *testing.T) {
	srv := statusServer(t, http.StatusServiceUnavailable, nil)
	code, stderr := runHealthcheck(map[string]string{app.EnvOpsListen: srv.Listener.Addr().String()})
	if code != 1 || !strings.Contains(stderr, "503") {
		t.Errorf("exit %d, stderr %q; want 1 and the status", code, stderr)
	}
}

func TestHealthcheckExitsOneWhenOpsListenerIsOff(t *testing.T) {
	code, stderr := runHealthcheck(map[string]string{app.EnvOpsListen: "off"})
	if code != 1 || strings.TrimSpace(stderr) != "ops listener disabled" {
		t.Errorf("exit %d, stderr %q; want 1 and \"ops listener disabled\"", code, stderr)
	}
}

func TestHealthcheckExitsOneWhenConnectionRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	code, stderr := runHealthcheck(map[string]string{app.EnvOpsListen: addr})
	if code != 1 || stderr == "" {
		t.Errorf("exit %d, stderr %q; want 1 and the error", code, stderr)
	}
}
