package app

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

const jsonBody = `{"price":42,"name":"測試"}`

func jsonOrigin(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(jsonBody))
	}
}

func TestJSONURLIsFetchedByTheHTTPBackend(t *testing.T) {
	cfg := baseConfig(t)
	cfg.HTTP = newOrigin(t, jsonOrigin(t))
	srv := start(t, cfg)

	res := srv.fetch(t, map[string]any{"url": "https://api.example.com/v1/quote.json"})

	if res.Backend != "http" || res.Target.Class != "ok" || res.Target.Code != 200 {
		t.Errorf("backend %q, target %+v", res.Backend, res.Target)
	}
	if res.Content.Encoding != "utf8" || res.Content.Data != jsonBody {
		t.Errorf("content encoding %q, data %q", res.Content.Encoding, res.Content.Data)
	}
	if res.Content.Type != "application/json; charset=utf-8" {
		t.Errorf("content type %q", res.Content.Type)
	}
}

func TestPageURLIsFetchedThroughReader(t *testing.T) {
	srv := start(t, baseConfig(t))

	res := srv.fetch(t, map[string]any{"url": "https://www.example.com/news/article"})

	if res.Backend != "reader" {
		t.Errorf("backend %q", res.Backend)
	}
	if !strings.HasPrefix(res.Content.Type, "text/markdown") || res.Content.Data != "# Hello\n" {
		t.Errorf("content type %q, data %q", res.Content.Type, res.Content.Data)
	}
	if res.FinalURL == nil || *res.FinalURL != "https://www.example.com/news/article" {
		t.Errorf("final_url %v", res.FinalURL)
	}
}

func TestStoredResultIsServedBackFromItsBlob(t *testing.T) {
	cfg := baseConfig(t)
	cfg.HTTP = newOrigin(t, jsonOrigin(t))
	srv := start(t, cfg)

	res := srv.fetch(t, map[string]any{"url": "https://api.example.com/quote.json", "mode": "stored"})
	if res.Blob == nil || res.Blob.Ref == "" {
		t.Fatalf("blob %v", res.Blob)
	}

	status, body := srv.get(t, res.Blob.URL)
	if status != http.StatusOK || string(body) != jsonBody {
		t.Errorf("GET %s: status %d, body %q", res.Blob.URL, status, body)
	}
}

func TestPrivateHostIsForbidden(t *testing.T) {
	srv := start(t, baseConfig(t))

	status, body := srv.post(t, "/v1/fetch", map[string]any{"url": "http://127.0.0.1/x"}, nil)

	if e := decodeError(t, body); status != http.StatusForbidden || e.Error.Code != "host_forbidden" {
		t.Errorf("status %d, body %s", status, body)
	}
}

func TestBearerTokenIsRequiredWhenConfigured(t *testing.T) {
	cfg := baseConfig(t)
	cfg.Token = "s3cret-token"
	srv := start(t, cfg)
	req := map[string]any{"url": "https://www.example.com/"}

	if status, body := srv.post(t, "/v1/fetch", req, nil); status != http.StatusUnauthorized {
		t.Errorf("without token: status %d, body %s", status, body)
	}
	auth := http.Header{"Authorization": {"Bearer s3cret-token"}}
	if status, body := srv.post(t, "/v1/fetch", req, auth); status != http.StatusOK {
		t.Errorf("with token: status %d, body %s", status, body)
	}
}

func TestIdentitySecretsReachTheOrigin(t *testing.T) {
	seen := make(chan http.Header, 1)
	cfg := baseConfig(t)
	cfg.HTTP = newOrigin(t, func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	})
	cfg.ProfileFile = writeFile(t, "profiles.yaml", `
version: 1
identities:
  api-session:
    cookies: { SESSION: "secret://api/session" }
    headers: { X-Token: "secret://api/token" }
profiles:
  api:
    match: [api.example.com]
    identity: api-session
`)
	cfg.SecretsFile = writeFile(t, "secrets.env", "api/session=abc==\napi/token=tok-123\n")
	srv := start(t, cfg)

	srv.fetch(t, map[string]any{"url": "https://api.example.com/me.json"})

	h := <-seen
	if got := h.Get("Cookie"); got != "SESSION=abc==" {
		t.Errorf("Cookie = %q", got)
	}
	if got := h.Get("X-Token"); got != "tok-123" {
		t.Errorf("X-Token = %q", got)
	}
}

func TestStartupFailsOnAnInvalidProfileFile(t *testing.T) {
	cfg := baseConfig(t)
	cfg.ProfileFile = writeFile(t, "profiles.yaml", "version: 1\nunknown_key: true\n")

	err := startFails(t, cfg)

	if !strings.Contains(err.Error(), "unknown_key") {
		t.Errorf("error %q does not name the bad key", err)
	}
}

func TestStartupFailsOnAMissingProfileFile(t *testing.T) {
	cfg := baseConfig(t)
	cfg.ProfileFile = t.TempDir() + "/nope.yaml"

	startFails(t, cfg)
}

func TestStartupFailsOnAMissingSecretWithoutRevealingValues(t *testing.T) {
	cfg := baseConfig(t)
	cfg.ProfileFile = writeFile(t, "profiles.yaml", `
version: 1
identities:
  api-session:
    cookies: { SESSION: "secret://api/missing" }
`)
	cfg.SecretsFile = writeFile(t, "secrets.env", "api/other=VERY-SECRET-VALUE\n")

	err := startFails(t, cfg)

	if !strings.Contains(err.Error(), "secret://api/missing") {
		t.Errorf("error %q does not name the reference", err)
	}
	if strings.Contains(err.Error(), "VERY-SECRET-VALUE") {
		t.Errorf("error %q reveals a secret value", err)
	}
}

func TestStartupFailsWithoutReaderURL(t *testing.T) {
	cfg := baseConfig(t)
	cfg.ReaderURL = ""

	startFails(t, cfg)
}

func TestStartupFailsWithoutBlobRoot(t *testing.T) {
	cfg := baseConfig(t)
	cfg.BlobRoot = ""

	startFails(t, cfg)
}

func TestCancellingTheContextShutsTheServerDownGracefully(t *testing.T) {
	cfg := baseConfig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, func(a, _ net.Addr) { ready <- a }) }()
	var addr net.Addr
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("Run failed at startup: %v", err)
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if c, err := net.DialTimeout("tcp", addr.String(), time.Second); err == nil {
		_ = c.Close()
		t.Errorf("listener on %s still accepts connections", addr)
	}
}
