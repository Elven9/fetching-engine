package app

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

// TestDebugLogsRevealNoSecretQueryOrToken runs fetches with an identity cookie and header
// from secrets, a query string and the API token, with the whole log at debug, and checks
// that no line carries any of them (logging.md, Redaction and Implementation Plan 5).
func TestDebugLogsRevealNoSecretQueryOrToken(t *testing.T) {
	const (
		cookieSecret = "COOKIE-SECRET-7f3a"
		headerSecret = "HEADER-SECRET-91bc"
		querySecret  = "QUERY-SECRET-4d20"
		token        = "API-TOKEN-SECRET-c55e"
	)
	seen := make(chan http.Header, 1)
	cfg := baseConfig(t)
	cfg.Token = token
	cfg.HTTP = newOrigin(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case seen <- r.Header.Clone():
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	})
	cfg.ProfileFile = writeFile(t, "profiles.yaml", `
version: 1
identities:
  api-session:
    cookies: { SESSION: "secret://api/session" }
    headers: { X-Api-Key: "secret://api/key" }
profiles:
  api:
    match: [api.example.com]
    identity: api-session
`)
	cfg.SecretsFile = writeFile(t, "secrets.env", "api/session="+cookieSecret+"\napi/key="+headerSecret+"\n")
	logs := captureLogs(&cfg, slog.LevelDebug)
	srv := start(t, cfg)
	auth := http.Header{"Authorization": {"Bearer " + token}}

	for _, u := range []string{
		"https://api.example.com/me.json?q=" + querySecret + "#frag-" + querySecret,
		"https://www.example.com/news?q=" + querySecret,
	} {
		if status, body := srv.post(t, "/v1/fetch", map[string]any{"url": u}, auth); status != http.StatusOK {
			t.Fatalf("fetch %s: status %d, body %s", u, status, body)
		}
	}
	if status, _ := srv.post(t, "/v1/fetch", map[string]any{"url": "http://127.0.0.1/x?q=" + querySecret}, auth); status != http.StatusForbidden {
		t.Fatalf("forbidden fetch: status %d", status)
	}
	h := <-seen
	if h.Get("X-Api-Key") != headerSecret || !strings.Contains(h.Get("Cookie"), cookieSecret) {
		t.Fatalf("the identity did not reach the origin: %v", h)
	}
	srv.stop()
	if err := srv.wait(t); err != nil {
		t.Fatalf("Run returned %v", err)
	}

	lines := logs.lines(t)
	debug := false
	for _, l := range lines {
		if l["level"] == "DEBUG" {
			debug = true
		}
	}
	if !debug {
		t.Fatalf("no debug line was logged; the test does not cover debug:\n%s", logs)
	}
	if l := logs.find(t, "fetch finished"); l["host"] != "api.example.com" || l["path"] != "/me.json" {
		t.Errorf("fetch finished target %v %v, want api.example.com /me.json", l["host"], l["path"])
	}
	for _, secret := range []string{cookieSecret, headerSecret, querySecret, token, "q="} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log reveals %q:\n%s", secret, logs)
		}
	}
}

func TestEveryLogLineNamesItsComponentAndUsesTheErrorKey(t *testing.T) {
	cfg := baseConfig(t)
	cfg.HTTP = newOrigin(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	})
	logs := captureLogs(&cfg, slog.LevelDebug)
	srv := start(t, cfg)

	srv.fetch(t, map[string]any{"url": "https://api.example.com/missing.json"})
	srv.post(t, "/v1/fetch", map[string]any{"url": "not a url"}, nil)
	srv.stop()
	if err := srv.wait(t); err != nil {
		t.Fatalf("Run returned %v", err)
	}

	components := map[string]bool{}
	for _, l := range logs.lines(t) {
		c, _ := l["component"].(string)
		if c == "" {
			t.Errorf("line without component: %v", l)
		}
		components[c] = true
		if _, ok := l["err"]; ok {
			t.Errorf("line uses the key \"err\": %v", l)
		}
	}
	for _, c := range []string{"app", "api", "scheduler"} {
		if !components[c] {
			t.Errorf("no line from component %q in:\n%s", c, logs)
		}
	}
}
