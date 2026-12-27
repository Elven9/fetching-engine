// Package metrics defines every Prometheus metric of the engine and serves them (metrics.md).
// It is the only package importing the Prometheus client, and it uses its own Registry, not the
// global default.
package metrics

import (
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Elven9/fetch-engine/internal/api"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

const namespace = "fetch_engine"

// Label values used for the series created at startup (metrics.md, Label values).
const labelNone = "none" // backend/cost on admissions_total when Admission refused before routing

// BuildInfo is reported as fetch_engine_build_info (build-deploy.md, Version Injection).
type BuildInfo struct{ Version, Revision, GoVersion string }

// Metrics holds the engine's registry and every metric of the catalog (metrics.md, Metric
// Catalog). Its observers are safe for concurrent use and never block.
type Metrics struct {
	reg    *prometheus.Registry
	logger atomic.Pointer[slog.Logger]
	gauges *gaugeCollector

	httpRequests     *prometheus.CounterVec
	httpDuration     *prometheus.HistogramVec
	fetchResults     *prometheus.CounterVec
	fetchFlags       *prometheus.CounterVec
	fetchDuration    *prometheus.HistogramVec
	admissions       *prometheus.CounterVec
	queueWait        *prometheus.HistogramVec
	retries          *prometheus.CounterVec
	retryDelay       prometheus.Histogram
	pauses           *prometheus.CounterVec
	starvationGuard  prometheus.Counter
	attempts         *prometheus.CounterVec
	attemptDuration  *prometheus.HistogramVec
	blobOps          *prometheus.CounterVec
	blobWrittenBytes prometheus.Counter
	buildInfo        *prometheus.GaugeVec
}

// Buckets in seconds (metrics.md, Buckets).
var (
	waitBuckets    = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300}
	attemptBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30, 45, 60}
	requestBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600}
)

// Fixed label values (metrics.md, Label values).
var (
	routes = []api.Route{api.RouteFetch, api.RouteBlob, api.RouteBlobMeta, api.RouteOther}
	states = []scheduler.State{scheduler.StateDone, scheduler.StateFailed}
	costs  = []executor.CostClass{executor.CostHTTP, executor.CostLight, executor.CostHeavy}
	// routings are the backend/cost pairs Admission can build: the HTTP backend always costs
	// http, Reader costs light or heavy.
	routings = []struct {
		backend executor.BackendKind
		cost    executor.CostClass
	}{
		{executor.BackendHTTP, executor.CostHTTP},
		{executor.BackendReader, executor.CostLight},
		{executor.BackendReader, executor.CostHeavy},
	}
	admissionResults = []api.AdmissionResult{
		api.AdmissionAccepted, api.AdmissionInvalidRequest, api.AdmissionModeNotSupported,
		api.AdmissionHostForbidden, api.AdmissionQueueFull, api.AdmissionShuttingDown,
	}
	blobOps     = []api.BlobOp{api.BlobPut, api.BlobGet, api.BlobMeta}
	blobResults = []api.BlobResult{
		api.BlobOK, api.BlobExists, api.BlobNotFound, api.BlobInvalidRef, api.BlobChecksum,
		api.BlobTooLarge, api.BlobError,
	}
)

// New registers every metric of the catalog, the scheduler gauge collector, the build info and
// the standard Go and process collectors on a new Registry, and creates every series with fixed
// label values at 0 (metrics.md, Metric Catalog). A registration failure (a duplicate metric)
// is a bug: New panics, which fails startup.
func New(info BuildInfo) *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "http_requests_total",
			Help: "API responses by route and HTTP status.",
		}, []string{"route", "status"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "http_request_duration_seconds",
			Help: "API request duration.", Buckets: requestBuckets,
		}, []string{"route"}),
		fetchResults: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "fetch_results_total",
			Help: "Final results of accepted fetches.",
		}, []string{"profile", "backend", "state", "reason"}),
		fetchFlags: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "fetch_flags_total",
			Help: "Flags on final results.",
		}, []string{"profile", "flag"}),
		fetchDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "fetch_duration_seconds",
			Help: "Submit to final result of accepted fetches.", Buckets: requestBuckets,
		}, []string{"backend", "state"}),
		admissions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "admissions_total",
			Help: "Fetch requests at the door by result.",
		}, []string{"result", "backend", "cost"}),
		queueWait: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "queue_wait_seconds",
			Help: "Queue time per attempt start.", Buckets: waitBuckets,
		}, []string{"cost", "attempt"}),
		retries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "retries_total",
			Help: "Retries scheduled, by matched retry.on entry.",
		}, []string{"profile", "reason"}),
		retryDelay: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: namespace, Name: "retry_delay_seconds",
			Help: "Backoff delay chosen per retry.", Buckets: waitBuckets,
		}),
		pauses: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "pauses_total",
			Help: "Pauses set or extended from Retry-After.",
		}, []string{"profile"}),
		starvationGuard: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "starvation_guard_total",
			Help: "Starvation guard activations.",
		}),
		attempts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "attempts_total",
			Help: "Every attempt, by outcome and throttling code.",
		}, []string{"backend", "cost", "outcome", "code"}),
		attemptDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "attempt_duration_seconds",
			Help: "Attempt duration.", Buckets: attemptBuckets,
		}, []string{"backend", "cost"}),
		blobOps: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "blob_operations_total",
			Help: "Blob store calls by result.",
		}, []string{"op", "result"}),
		blobWrittenBytes: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "blob_written_bytes_total",
			Help: "Bytes of successful blob puts.",
		}),
		buildInfo: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Name: "build_info",
			Help: "Build information; always 1.",
		}, []string{"version", "revision", "go_version"}),
		gauges: newGaugeCollector(),
	}
	m.logger.Store(slog.Default())
	m.reg.MustRegister(
		m.httpRequests, m.httpDuration, m.fetchResults, m.fetchFlags, m.fetchDuration,
		m.admissions, m.queueWait, m.retries, m.retryDelay, m.pauses, m.starvationGuard,
		m.attempts, m.attemptDuration, m.blobOps, m.blobWrittenBytes, m.buildInfo, m.gauges,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	m.buildInfo.WithLabelValues(info.Version, info.Revision, info.GoVersion).Set(1)
	m.precreate()
	return m
}

// precreate creates every series whose label values are all fixed, at 0, so rate() works from
// the first scrape. Series with a profile label, an HTTP status or an attempt outcome appear
// on first use.
func (m *Metrics) precreate() {
	for _, r := range routes {
		m.httpDuration.WithLabelValues(string(r))
	}
	for _, res := range admissionResults {
		m.admissions.WithLabelValues(string(res), labelNone, labelNone)
		for _, p := range routings {
			m.admissions.WithLabelValues(string(res), string(p.backend), string(p.cost))
		}
	}
	for _, p := range routings {
		m.attemptDuration.WithLabelValues(string(p.backend), string(p.cost))
	}
	for _, b := range []executor.BackendKind{executor.BackendHTTP, executor.BackendReader} {
		for _, s := range states {
			m.fetchDuration.WithLabelValues(string(b), string(s))
		}
	}
	for _, c := range costs {
		m.queueWait.WithLabelValues(string(c), attemptFirst)
		m.queueWait.WithLabelValues(string(c), attemptRetry)
	}
	for _, op := range blobOps {
		for _, res := range blobResults {
			m.blobOps.WithLabelValues(string(op), string(res))
		}
	}
}

// SetLogger sets the logger a failed collection during a scrape is reported on, at error level
// as "metrics collection failed" with an "error" field (metrics.md, Errors). Until it is
// called, slog.Default() is used; nil restores it. It is safe to call at any time.
func (m *Metrics) SetLogger(l *slog.Logger) {
	if l == nil {
		l = slog.Default()
	}
	m.logger.Store(l)
}

// GaugesFrom sets the source of the scheduler gauges (queue_tasks, queue_capacity_tasks,
// pool_used_units, pool_capacity_units, inflight_attempts, paused_keys); src is called at
// every scrape. Until it is called those metrics are absent from the output.
func (m *Metrics) GaugesFrom(src func() scheduler.Gauges) { m.gauges.setSource(src) }

// Handler serves the registry in the Prometheus text format for /metrics (metrics.md, Ops
// Listener). A failing collector does not fail the scrape: the rest is served and the error is
// logged.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{
		ErrorHandling: promhttp.ContinueOnError,
		ErrorLog:      errorLog{m},
	})
}

// errorLog adapts promhttp's Logger to the Metrics logger.
type errorLog struct{ m *Metrics }

func (e errorLog) Println(v ...any) {
	e.m.logger.Load().Error("metrics collection failed", "error", fmt.Sprint(v...))
}
