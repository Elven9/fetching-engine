package app

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor/httpbackend"
)

// originIP is the public-looking address every fake origin host resolves to.
var originIP = netip.MustParseAddr("203.0.113.10")

// fakeNet resolves every host to originIP and dials originIP (any port) to a local origin.
type fakeNet struct{ origin string }

func (n fakeNet) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{originIP}, nil
}

func (n fakeNet) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if host != originIP.String() {
		return nil, fmt.Errorf("fake net: no route to %s", addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, n.origin)
}

// newOrigin starts a local TLS origin (certificate valid for example.com and *.example.com)
// and returns HTTP backend options that route every public host to it.
func newOrigin(t *testing.T, h http.HandlerFunc) httpbackend.Options {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	n := fakeNet{origin: srv.Listener.Addr().String()}
	return httpbackend.Options{RootCAs: pool, Dial: n.Dial, Resolver: n}
}

// newReader starts a fake Reader that answers every request with content as markdown.
func newReader(t *testing.T, content string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200, "status": 20000,
			"data": map[string]any{"url": req.URL, "title": "t", "content": content},
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// baseConfig is a valid configuration with a fake Reader and a temporary blob root.
func baseConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Listen:       "127.0.0.1:0",
		OpsListen:    "127.0.0.1:0",
		ReaderURL:    newReader(t, "# Hello\n"),
		BlobRoot:     t.TempDir(),
		DrainTimeout: 2 * time.Second,
	}
}

// running is a server started by Run in the background.
type running struct {
	base    string
	addr    net.Addr
	opsBase string   // "" when the ops listener is off
	opsAddr net.Addr // nil when the ops listener is off
	stop    context.CancelFunc
	done    chan struct{} // closed when Run has returned; err is then set
	err     error
}

// start runs the server and waits until it listens. The server is stopped at cleanup.
func start(t *testing.T, cfg Config) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan [2]net.Addr, 1)
	r := &running{stop: cancel, done: make(chan struct{})}
	go func() {
		r.err = Run(ctx, cfg, func(a, o net.Addr) { ready <- [2]net.Addr{a, o} })
		close(r.done)
	}()
	select {
	case a := <-ready:
		r.addr, r.opsAddr = a[0], a[1]
	case <-r.done:
		cancel()
		t.Fatalf("Run failed at startup: %v", r.err)
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("server did not become ready")
	}
	r.base = "http://" + r.addr.String()
	if r.opsAddr != nil {
		r.opsBase = "http://" + r.opsAddr.String()
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(15 * time.Second):
			t.Error("Run did not return after cancel")
		}
	})
	return r
}

// wait waits for Run to return after stop and gives its result.
func (r *running) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-r.done:
		return r.err
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return")
		return nil
	}
}

// getOps sends a GET to path on the ops listener.
func (r *running) getOps(t *testing.T, path string) (int, []byte) {
	t.Helper()
	if r.opsBase == "" {
		t.Fatal("ops listener is off")
	}
	req, err := http.NewRequest(http.MethodGet, r.opsBase+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return do(t, req)
}

// logBuffer collects JSON log output; it is safe for concurrent writes.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// lines decodes every log line.
func (l *logBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(l.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// find returns the first log line with msg, or fails the test.
func (l *logBuffer) find(t *testing.T, msg string) map[string]any {
	t.Helper()
	for _, m := range l.lines(t) {
		if m["msg"] == msg {
			return m
		}
	}
	t.Fatalf("no %q log line in:\n%s", msg, l.String())
	return nil
}

// captureLogs sets cfg.Logger to a JSON logger at level writing to the returned buffer, as
// cmd/server builds it.
func captureLogs(cfg *Config, level slog.Level) *logBuffer {
	buf := &logBuffer{}
	cfg.Logger = slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: level}))
	cfg.LogLevel = level
	return buf
}

// startFails runs the server with cfg and returns its startup error. The server must not
// become ready.
func startFails(t *testing.T, cfg Config) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := Run(ctx, cfg, func(a, _ net.Addr) { t.Errorf("server became ready on %s", a) })
	if err == nil {
		t.Fatal("Run succeeded, want a startup error")
	}
	return err
}

type fetchResponse struct {
	RequestID string   `json:"request_id"`
	State     string   `json:"state"`
	Flags     []string `json:"flags"`
	Backend   string   `json:"backend"`
	Target    struct {
		Class string `json:"class"`
		Code  int    `json:"code"`
	} `json:"target"`
	FinalURL *string `json:"final_url"`
	Content  *struct {
		Type     string `json:"type"`
		Size     int64  `json:"size"`
		SHA256   string `json:"sha256"`
		Encoding string `json:"encoding"`
		Data     string `json:"data"`
	} `json:"content"`
	Blob *struct {
		Ref string `json:"ref"`
		URL string `json:"url"`
	} `json:"blob"`
	Error *struct {
		Class   string `json:"class"`
		Message string `json:"message"`
	} `json:"error"`
}

type errorResponse struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// post sends a JSON body to path and returns the status and the raw response body.
func (r *running) post(t *testing.T, path string, body any, header http.Header) (int, []byte) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, r.base+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header[k] = v
	}
	return do(t, req)
}

func (r *running) get(t *testing.T, path string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, r.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return do(t, req)
}

func do(t *testing.T, req *http.Request) (int, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

// fetch posts a fetch request that must succeed with a 200 and decodes the result.
func (r *running) fetch(t *testing.T, body map[string]any) fetchResponse {
	t.Helper()
	status, b := r.post(t, "/v1/fetch", body, nil)
	if status != http.StatusOK {
		t.Fatalf("POST /v1/fetch: status %d, body %s", status, b)
	}
	var res fetchResponse
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	if res.State != "done" || res.Content == nil {
		t.Fatalf("state %q, content %v, error %+v, body %s", res.State, res.Content, res.Error, b)
	}
	return res
}

func decodeError(t *testing.T, b []byte) errorResponse {
	t.Helper()
	var e errorResponse
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return e
}

// writeFile writes content to name in a temporary directory and returns its path.
func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(strings.TrimLeft(content, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
