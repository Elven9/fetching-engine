package metrics_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/Elven9/fetch-engine/internal/api"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/metrics"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

func newMetrics() *metrics.Metrics {
	return metrics.New(metrics.BuildInfo{Version: "v0.2.0", Revision: "abc123", GoVersion: "go1.27.1"})
}

// compare checks the named metrics of m's registry against the text exposition want. Only
// samples, not HELP/TYPE lines, need to be in want: they are added from the registry.
func compare(t *testing.T, m *metrics.Metrics, want string, names ...string) {
	t.Helper()
	if err := testutil.GatherAndCompare(m.Registry(), strings.NewReader(withHeaders(t, m, want, names)), names...); err != nil {
		t.Error(err)
	}
}

// withHeaders prefixes want with the HELP and TYPE lines of names, as gathered from m.
func withHeaders(t *testing.T, m *metrics.Metrics, want string, names []string) string {
	t.Helper()
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, f := range families {
		for _, n := range names {
			if f.GetName() == n {
				fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", n, f.GetHelp(), n, strings.ToLower(f.GetType().String()))
			}
		}
	}
	return b.String() + want
}

// histogram returns the histogram series of name with exactly the given labels.
func histogram(t *testing.T, m *metrics.Metrics, name string, labels map[string]string) *dto.Histogram {
	t.Helper()
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, s := range f.GetMetric() {
			if labelsEqual(s.GetLabel(), labels) {
				return s.GetHistogram()
			}
		}
	}
	t.Fatalf("no %s series with labels %v", name, labels)
	return nil
}

func labelsEqual(got []*dto.LabelPair, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, l := range got {
		if v, ok := want[l.GetName()]; !ok || v != l.GetValue() {
			return false
		}
	}
	return true
}

func checkHistogram(t *testing.T, h *dto.Histogram, count uint64, sum float64) {
	t.Helper()
	if h.GetSampleCount() != count || h.GetSampleSum() != sum {
		t.Errorf("count %d sum %v, want %d and %v", h.GetSampleCount(), h.GetSampleSum(), count, sum)
	}
}

func bounds(h *dto.Histogram) []float64 {
	var b []float64
	for _, bk := range h.GetBucket() {
		b = append(b, bk.GetUpperBound())
	}
	return b
}

func task(name string, attempt int, backend executor.BackendKind, cost executor.CostClass) executor.Task {
	t := executor.Task{RequestID: "req-1", Attempt: attempt, URL: "https://example.com/x", Backend: backend, Cost: cost, PacingKey: "example.com"}
	if name != "" {
		t.Profile = &profile.Profile{Name: name}
	}
	return t
}

func TestHTTPRequestCountsByRouteAndStatus(t *testing.T) {
	m := newMetrics()
	o := m.API()
	o.HTTPRequest(api.RouteFetch, 200, 1500*time.Millisecond)
	o.HTTPRequest(api.RouteFetch, api.StatusClientGone, 500*time.Millisecond)
	o.HTTPRequest(api.RouteBlob, 404, 0)
	compare(t, m, `
fetch_engine_http_requests_total{route="blob",status="404"} 1
fetch_engine_http_requests_total{route="fetch",status="200"} 1
fetch_engine_http_requests_total{route="fetch",status="499"} 1
`, "fetch_engine_http_requests_total")
	h := histogram(t, m, "fetch_engine_http_request_duration_seconds", map[string]string{"route": "fetch"})
	checkHistogram(t, h, 2, 2)
	want := []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600}
	if got := bounds(h); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("buckets %v, want %v", got, want)
	}
}

func TestAdmittedUsesNoneBeforeRouting(t *testing.T) {
	m := newMetrics()
	o := m.API()
	o.Admitted(api.AdmissionOutcome{Result: api.AdmissionInvalidRequest})
	o.Admitted(api.AdmissionOutcome{Result: api.AdmissionAccepted, Backend: executor.BackendReader, Cost: executor.CostHeavy})
	o.Admitted(api.AdmissionOutcome{Result: api.AdmissionAccepted, Backend: executor.BackendReader, Cost: executor.CostHeavy})
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, f := range families {
		if f.GetName() != "fetch_engine_admissions_total" {
			continue
		}
		for _, s := range f.GetMetric() {
			l := map[string]string{}
			for _, p := range s.GetLabel() {
				l[p.GetName()] = p.GetValue()
			}
			got[l["result"]+"/"+l["backend"]+"/"+l["cost"]] = s.GetCounter().GetValue()
		}
	}
	if got["invalid_request/none/none"] != 1 || got["accepted/reader/heavy"] != 2 {
		t.Errorf("admissions %v", got)
	}
}

func TestFetchFinishedCountsResultsFlagsAndDuration(t *testing.T) {
	m := newMetrics()
	m.API().FetchFinished(api.FetchOutcome{
		Profile: "news", Backend: executor.BackendHTTP, Cost: executor.CostHTTP,
		State: scheduler.StateDone, Reason: "target_error",
		Flags:    []scheduler.Flag{scheduler.FlagTargetError, scheduler.FlagRetriesExhausted},
		Attempts: 3, Duration: 2 * time.Second,
	})
	compare(t, m, `
fetch_engine_fetch_results_total{backend="http",profile="news",reason="target_error",state="done"} 1
fetch_engine_fetch_flags_total{flag="retries_exhausted",profile="news"} 1
fetch_engine_fetch_flags_total{flag="target_error",profile="news"} 1
`, "fetch_engine_fetch_results_total", "fetch_engine_fetch_flags_total")
	checkHistogram(t, histogram(t, m, "fetch_engine_fetch_duration_seconds", map[string]string{"backend": "http", "state": "done"}), 1, 2)
}

func TestBlobOpCountsCallsAndBytesOfSuccessfulPuts(t *testing.T) {
	m := newMetrics()
	o := m.API()
	o.BlobOp(api.BlobPut, api.BlobOK, 100)
	o.BlobOp(api.BlobPut, api.BlobExists, 50)
	o.BlobOp(api.BlobGet, api.BlobOK, 70)
	o.BlobOp(api.BlobPut, api.BlobOK, 5)
	compare(t, m, `
fetch_engine_blob_written_bytes_total 105
`, "fetch_engine_blob_written_bytes_total")
	families, _ := m.Registry().Gather()
	for _, f := range families {
		if f.GetName() != "fetch_engine_blob_operations_total" {
			continue
		}
		for _, s := range f.GetMetric() {
			var op, res string
			for _, l := range s.GetLabel() {
				if l.GetName() == "op" {
					op = l.GetValue()
				} else {
					res = l.GetValue()
				}
			}
			want := map[string]float64{"put/ok": 2, "put/exists": 1, "get/ok": 1}[op+"/"+res]
			if got := s.GetCounter().GetValue(); got != want {
				t.Errorf("blob_operations_total{op=%q,result=%q} = %v, want %v", op, res, got, want)
			}
		}
	}
}

func TestStartedObservesQueueWaitByAttempt(t *testing.T) {
	m := newMetrics()
	o := m.Scheduler()
	o.Started(task("news", 1, executor.BackendReader, executor.CostLight), 250*time.Millisecond)
	o.Started(task("news", 2, executor.BackendReader, executor.CostLight), time.Second)
	o.Started(task("news", 3, executor.BackendReader, executor.CostLight), time.Second)
	first := histogram(t, m, "fetch_engine_queue_wait_seconds", map[string]string{"cost": "light", "attempt": "first"})
	checkHistogram(t, first, 1, 0.25)
	checkHistogram(t, histogram(t, m, "fetch_engine_queue_wait_seconds", map[string]string{"cost": "light", "attempt": "retry"}), 2, 2)
	want := []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300}
	if got := bounds(first); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("buckets %v, want %v", got, want)
	}
}

func TestAttemptFinishedLabelsOutcomeAndCode(t *testing.T) {
	m := newMetrics()
	o := m.Scheduler()
	httpTask := task("api", 1, executor.BackendHTTP, executor.CostHTTP)
	readerTask := task("news", 1, executor.BackendReader, executor.CostHeavy)
	o.AttemptFinished(httpTask, executor.AttemptResult{Backend: executor.BackendHTTP, Target: executor.TargetFromCode(200), Duration: time.Second})
	o.AttemptFinished(httpTask, executor.AttemptResult{Backend: executor.BackendHTTP, Target: executor.TargetFromCode(429)})
	o.AttemptFinished(httpTask, executor.AttemptResult{Backend: executor.BackendHTTP, Target: executor.TargetFromCode(503)})
	o.AttemptFinished(httpTask, executor.AttemptResult{Backend: executor.BackendHTTP, Target: executor.TargetFromCode(404)})
	o.AttemptFinished(httpTask, executor.AttemptResult{Backend: executor.BackendHTTP, Err: executor.NewError(executor.ClassTargetTimeout, "slow")})
	// Reader 2xx/3xx: class unknown, no code; Backend empty falls back to the task's.
	o.AttemptFinished(readerTask, executor.AttemptResult{Target: executor.TargetStatus{Class: executor.TargetUnknown}, Duration: 3 * time.Second})
	o.AttemptFinished(readerTask, executor.AttemptResult{Backend: executor.BackendReader, Err: executor.NewError(executor.ClassBackendUnavailable, "down")})
	compare(t, m, `
fetch_engine_attempts_total{backend="http",code="429",cost="http",outcome="client_error"} 1
fetch_engine_attempts_total{backend="http",code="503",cost="http",outcome="server_error"} 1
fetch_engine_attempts_total{backend="http",code="none",cost="http",outcome="target_timeout"} 1
fetch_engine_attempts_total{backend="http",code="other",cost="http",outcome="client_error"} 1
fetch_engine_attempts_total{backend="http",code="other",cost="http",outcome="ok"} 1
fetch_engine_attempts_total{backend="reader",code="none",cost="heavy",outcome="backend_unavailable"} 1
fetch_engine_attempts_total{backend="reader",code="none",cost="heavy",outcome="ok"} 1
`, "fetch_engine_attempts_total")
	checkHistogram(t, histogram(t, m, "fetch_engine_attempt_duration_seconds", map[string]string{"backend": "http", "cost": "http"}), 5, 1)
	h := histogram(t, m, "fetch_engine_attempt_duration_seconds", map[string]string{"backend": "reader", "cost": "heavy"})
	checkHistogram(t, h, 2, 3)
	want := []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30, 45, 60}
	if got := bounds(h); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("buckets %v, want %v", got, want)
	}
}

func TestRetriedCountsByProfileAndReason(t *testing.T) {
	m := newMetrics()
	o := m.Scheduler()
	o.Retried(task("news", 1, executor.BackendReader, executor.CostLight), "target_timeout", 2*time.Second)
	o.Retried(task("", 2, executor.BackendHTTP, executor.CostHTTP), "429", 500*time.Millisecond)
	compare(t, m, `
fetch_engine_retries_total{profile="default",reason="429"} 1
fetch_engine_retries_total{profile="news",reason="target_timeout"} 1
`, "fetch_engine_retries_total")
	families, _ := m.Registry().Gather()
	for _, f := range families {
		if f.GetName() == "fetch_engine_retry_delay_seconds" {
			checkHistogram(t, f.GetMetric()[0].GetHistogram(), 2, 2.5)
			return
		}
	}
	t.Error("no fetch_engine_retry_delay_seconds")
}

func TestPausedCountsByProfile(t *testing.T) {
	m := newMetrics()
	o := m.Scheduler()
	o.Paused(task("news", 1, executor.BackendHTTP, executor.CostHTTP), time.Minute)
	o.Paused(task("news", 1, executor.BackendHTTP, executor.CostHTTP), time.Minute)
	o.Paused(task("", 1, executor.BackendHTTP, executor.CostHTTP), time.Second)
	compare(t, m, `
fetch_engine_pauses_total{profile="default"} 1
fetch_engine_pauses_total{profile="news"} 2
`, "fetch_engine_pauses_total")
}

func TestStarvationGuardCounts(t *testing.T) {
	m := newMetrics()
	m.Scheduler().StarvationGuard()
	m.Scheduler().StarvationGuard()
	compare(t, m, `
fetch_engine_starvation_guard_total 2
`, "fetch_engine_starvation_guard_total")
}

func TestFixedSeriesStartAtZero(t *testing.T) {
	m := newMetrics()
	var adm strings.Builder
	for _, res := range []string{"accepted", "host_forbidden", "invalid_request", "mode_not_supported", "queue_full", "shutting_down"} {
		for _, bc := range [][2]string{{"http", "http"}, {"none", "none"}, {"reader", "heavy"}, {"reader", "light"}} {
			fmt.Fprintf(&adm, "fetch_engine_admissions_total{backend=%q,cost=%q,result=%q} 0\n", bc[0], bc[1], res)
		}
	}
	compare(t, m, adm.String(), "fetch_engine_admissions_total")
	compare(t, m, `
fetch_engine_blob_written_bytes_total 0
fetch_engine_starvation_guard_total 0
`, "fetch_engine_blob_written_bytes_total", "fetch_engine_starvation_guard_total")
	counts := map[string]int{
		"fetch_engine_blob_operations_total":         3 * 7,
		"fetch_engine_http_request_duration_seconds": 4,
		"fetch_engine_fetch_duration_seconds":        2 * 2,
		"fetch_engine_queue_wait_seconds":            3 * 2,
		"fetch_engine_attempt_duration_seconds":      3,
		"fetch_engine_retry_delay_seconds":           1,
		"fetch_engine_http_requests_total":           0,
		"fetch_engine_fetch_results_total":           0,
		"fetch_engine_retries_total":                 0,
		"fetch_engine_pauses_total":                  0,
	}
	for name, want := range counts {
		got, err := testutil.GatherAndCount(m.Registry(), name)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: %d series, want %d", name, got, want)
		}
	}
	h := histogram(t, m, "fetch_engine_http_request_duration_seconds", map[string]string{"route": "other"})
	checkHistogram(t, h, 0, 0)
}

var gaugeNames = []string{
	"fetch_engine_queue_tasks", "fetch_engine_queue_capacity_tasks", "fetch_engine_pool_used_units",
	"fetch_engine_pool_capacity_units", "fetch_engine_inflight_attempts", "fetch_engine_paused_keys",
}

func TestGaugesAbsentWithoutSource(t *testing.T) {
	m := newMetrics()
	n, err := testutil.GatherAndCount(m.Registry(), gaugeNames...)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d gauge series before GaugesFrom, want 0", n)
	}
}

func TestGaugesReportSnapshotAtScrape(t *testing.T) {
	m := newMetrics()
	calls := 0
	m.GaugesFrom(func() scheduler.Gauges {
		calls++
		return scheduler.Gauges{
			Queued:        map[string]int{"news": 3, "default": 1},
			Delayed:       map[string]int{"api": 2},
			QueueTotal:    6,
			QueueMaxTotal: 10000,
			Pools:         map[string]scheduler.PoolUse{"http": {Used: 4, Capacity: 64}, "reader": {Used: 5, Capacity: 8}},
			Inflight:      map[executor.CostClass]int{executor.CostHTTP: 4, executor.CostHeavy: 1},
			PausedKeys:    2,
		}
	})
	compare(t, m, `
fetch_engine_inflight_attempts{cost="heavy"} 1
fetch_engine_inflight_attempts{cost="http"} 4
fetch_engine_inflight_attempts{cost="light"} 0
fetch_engine_paused_keys 2
fetch_engine_pool_capacity_units{pool="http"} 64
fetch_engine_pool_capacity_units{pool="reader"} 8
fetch_engine_pool_used_units{pool="http"} 4
fetch_engine_pool_used_units{pool="reader"} 5
fetch_engine_queue_capacity_tasks 10000
fetch_engine_queue_tasks{profile="api",state="delayed"} 2
fetch_engine_queue_tasks{profile="api",state="queued"} 0
fetch_engine_queue_tasks{profile="default",state="delayed"} 0
fetch_engine_queue_tasks{profile="default",state="queued"} 1
fetch_engine_queue_tasks{profile="news",state="delayed"} 0
fetch_engine_queue_tasks{profile="news",state="queued"} 3
`, gaugeNames...)
	if calls == 0 {
		t.Error("source not called at scrape")
	}
}

func TestBuildInfoIsOne(t *testing.T) {
	m := newMetrics()
	compare(t, m, `
fetch_engine_build_info{go_version="go1.27.1",revision="abc123",version="v0.2.0"} 1
`, "fetch_engine_build_info")
}

func TestHandlerServesTextFormat(t *testing.T) {
	m := newMetrics()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type %q, want text/plain", ct)
	}
	for _, want := range []string{"fetch_engine_build_info{", "go_goroutines", "process_"} {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("body lacks %q", want)
		}
	}
}

// failingCollector reports an error on every collection.
type failingCollector struct{ desc *prometheus.Desc }

func (c failingCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc }
func (c failingCollector) Collect(ch chan<- prometheus.Metric) {
	ch <- prometheus.NewInvalidMetric(c.desc, errors.New("boom"))
}

func TestCollectionErrorIsLoggedAndRestServed(t *testing.T) {
	m := newMetrics()
	m.Registry().MustRegister(failingCollector{prometheus.NewDesc("test_failing", "Fails.", nil, nil)})
	var logs bytes.Buffer
	m.SetLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "fetch_engine_build_info{") {
		t.Errorf("status %d; body served without build_info", rec.Code)
	}
	var entry struct {
		Level, Msg, Error string
	}
	if err := json.Unmarshal(bytes.SplitN(logs.Bytes(), []byte("\n"), 2)[0], &entry); err != nil {
		t.Fatalf("log %q: %v", logs.String(), err)
	}
	if entry.Level != "ERROR" || entry.Msg != "metrics collection failed" || !strings.Contains(entry.Error, "boom") {
		t.Errorf("log entry %+v", entry)
	}
}
