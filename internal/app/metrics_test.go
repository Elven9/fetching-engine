package app

import (
	"bufio"
	"bytes"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sample is one series of a Prometheus text exposition.
type sample struct {
	name   string
	labels map[string]string
	value  float64
}

// parseMetrics reads the samples of a text exposition. Label values must not contain commas
// or escaped quotes, which holds for the engine's series.
func parseMetrics(t *testing.T, body []byte) []sample {
	t.Helper()
	var out []sample
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, val, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("bad metrics line %q", line)
		}
		v, err := strconv.ParseFloat(val, 64)
		if err != nil {
			t.Fatalf("bad value in %q: %v", line, err)
		}
		s := sample{name: series, labels: map[string]string{}, value: v}
		if name, rest, ok := strings.Cut(series, "{"); ok {
			s.name = name
			for kv := range strings.SplitSeq(strings.TrimSuffix(rest, "}"), ",") {
				if k, v, ok := strings.Cut(kv, "="); ok {
					s.labels[k] = strings.Trim(v, `"`)
				}
			}
		}
		out = append(out, s)
	}
	return out
}

// value returns the sum of the series of name whose labels include want, and whether any
// matched.
func value(samples []sample, name string, want map[string]string) (float64, bool) {
	var sum float64
	found := false
next:
	for _, s := range samples {
		if s.name != name {
			continue
		}
		for k, v := range want {
			if s.labels[k] != v {
				continue next
			}
		}
		sum += s.value
		found = true
	}
	return sum, found
}

func (r *running) metrics(t *testing.T) []sample {
	t.Helper()
	status, body := r.getOps(t, "/metrics")
	if status != http.StatusOK {
		t.Fatalf("GET /metrics: status %d", status)
	}
	return parseMetrics(t, body)
}

// TestMetricsCoverTheReferenceQueries runs one fetch of each outcome and checks that every
// series the reference queries use is exported with the expected counts (metrics.md,
// Implementation Plan 5).
func TestMetricsCoverTheReferenceQueries(t *testing.T) {
	var flaky atomic.Int32
	hit := make(chan struct{}, 4)
	release := make(chan struct{})
	var releaseOnce sync.Once
	cfg := baseConfig(t)
	cfg.HTTP = newOrigin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing.json":
			http.Error(w, "nope", http.StatusNotFound)
			return
		case "/flaky.json":
			if flaky.Add(1) == 1 {
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
		case "/slow.json":
			hit <- struct{}{}
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	})
	// Registered after the origin so it runs before the origin closes.
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	cfg.ProfileFile = writeFile(t, "profiles.yaml", `
version: 1
engine:
  queue: { max_total: 1 }
profiles:
  api:
    match: [api.example.com]
    pacing: { rate: 100/s, burst: 10, max_inflight: 4, key: api }
    retry: { max_attempts: 2, backoff: constant, base: 10ms, max: 10ms, on: ["503"] }
  slow:
    match: [slow.example.com]
    pacing: { rate: 100/s, burst: 10, max_inflight: 1, key: slow }
`)
	srv := start(t, cfg)

	// done/ok, done/target_error, and a retried 503 that ends done/ok.
	srv.fetch(t, map[string]any{"url": "https://api.example.com/ok.json"})
	srv.fetch(t, map[string]any{"url": "https://api.example.com/missing.json"})
	srv.fetch(t, map[string]any{"url": "https://api.example.com/flaky.json"})
	// Refused at the door: invalid_request and host_forbidden.
	if status, body := srv.post(t, "/v1/fetch", map[string]any{"url": "not a url"}, nil); status != http.StatusBadRequest {
		t.Fatalf("invalid request: status %d, body %s", status, body)
	}
	if status, body := srv.post(t, "/v1/fetch", map[string]any{"url": "http://127.0.0.1/x"}, nil); status != http.StatusForbidden {
		t.Fatalf("forbidden host: status %d, body %s", status, body)
	}
	// queue_full: one slow fetch runs, a second waits in the queue (max_total 1), a third is
	// refused.
	slowDone := make(chan int, 2)
	slowFetch := func() {
		resp, err := http.Post(srv.base+"/v1/fetch", "application/json",
			strings.NewReader(`{"url":"https://slow.example.com/slow.json"}`))
		if err != nil {
			slowDone <- 0
			return
		}
		_ = resp.Body.Close()
		slowDone <- resp.StatusCode
	}
	go slowFetch()
	select {
	case <-hit:
	case <-time.After(10 * time.Second):
		t.Fatal("the slow fetch never reached the origin")
	}
	go slowFetch()
	waitForMetric(t, srv, "fetch_engine_queue_tasks", map[string]string{"profile": "slow", "state": "queued"}, 1)
	if status, body := srv.post(t, "/v1/fetch", map[string]any{"url": "https://slow.example.com/slow.json"}, nil); status != http.StatusTooManyRequests {
		t.Fatalf("queue full: status %d, body %s", status, body)
	}
	saturated := srv.metrics(t)
	releaseOnce.Do(func() { close(release) })
	for range 2 {
		if status := <-slowDone; status != http.StatusOK {
			t.Errorf("slow fetch: status %d", status)
		}
	}

	m := srv.metrics(t)
	checks := []struct {
		name   string
		labels map[string]string
		min    float64
	}{
		{"fetch_engine_fetch_results_total", map[string]string{"profile": "api", "state": "done", "reason": "ok"}, 2},
		{"fetch_engine_fetch_results_total", map[string]string{"profile": "api", "state": "done", "reason": "target_error"}, 1},
		{"fetch_engine_admissions_total", map[string]string{"result": "accepted"}, 5},
		{"fetch_engine_admissions_total", map[string]string{"result": "invalid_request"}, 1},
		{"fetch_engine_admissions_total", map[string]string{"result": "host_forbidden"}, 1},
		{"fetch_engine_admissions_total", map[string]string{"result": "queue_full"}, 1},
		{"fetch_engine_queue_capacity_tasks", nil, 1},
		{"fetch_engine_queue_wait_seconds_bucket", map[string]string{"attempt": "first", "le": "+Inf"}, 5},
		{"fetch_engine_pool_capacity_units", map[string]string{"pool": "reader"}, 8},
		{"fetch_engine_retries_total", map[string]string{"profile": "api", "reason": "503"}, 1},
		{"fetch_engine_attempts_total", map[string]string{"backend": "http", "code": "503"}, 1},
		{"fetch_engine_attempts_total", map[string]string{"backend": "http", "outcome": "ok"}, 4},
	}
	for _, c := range checks {
		got, ok := value(m, c.name, c.labels)
		if !ok || got < c.min {
			t.Errorf("%s%v = %v (present %v), want ≥ %v", c.name, c.labels, got, ok, c.min)
		}
	}
	// Series read only as current state must be present (the reference queries divide them).
	for _, name := range []string{"fetch_engine_queue_tasks", "fetch_engine_pool_used_units"} {
		if _, ok := value(saturated, name, nil); !ok {
			t.Errorf("%s is missing", name)
		}
	}
	if got, _ := value(m, "fetch_engine_pool_used_units", map[string]string{"pool": "http"}); got != 0 {
		t.Errorf("pool_used_units{pool=http} = %v after every fetch finished, want 0", got)
	}
}

// waitForMetric polls /metrics until the series reaches want.
func waitForMetric(t *testing.T, srv *running, name string, labels map[string]string, want float64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got, _ := value(srv.metrics(t), name, labels); got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s%v never reached %v", name, labels, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
