# Metrics

Status: final (2026-12-25). Main design: [v0.2-design.md](../../v0.2-design.md).

## Responsibility

Does:

- Serve `/metrics` (Prometheus text format) and `/healthz` on a separate ops listener.
- Define every metric, its labels and buckets, using `github.com/prometheus/client_golang`.
- Define the observer interfaces the API handler and the Scheduler call, and the Scheduler's
  gauge snapshot.

Does not:

- Push metrics anywhere, or depend on a Prometheus server being present.
- Export per-host, per-URL or per-request series.
- Add metrics inside the Executor or its backends: every attempt result already passes through
  the Scheduler, which reports it.
- Replace logs: the request summary line ([logging.md](logging.md)) carries the per-request
  detail.

## Ops Listener

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `-ops-listen` | `FETCH_ENGINE_OPS_LISTEN` | `127.0.0.1:9464` (image: `:9464`) | Address of the ops listener; `off` disables it. In Compose its port is published for a remote Prometheus ([build-deploy.md](build-deploy.md#compose-deployment)) |

| Method | Path | Response |
|---|---|---|
| `GET` | `/metrics` | `promhttp.HandlerFor(registry, HandlerOpts{ErrorHandling: ContinueOnError})` |
| `GET` | `/healthz` | `200 ok` (text/plain) while serving; `503 draining` from the start of shutdown |
| other | other | 404; a non-GET method on a known path is 405 |

- No auth: the bearer token protects the API only. Access is limited by the publish address or a
  firewall. Nothing served here contains secrets, hosts, URLs or request IDs.
- `/healthz` is liveness only. It does not probe Reader or the blob store.
- Startup binds both listeners before serving either; a bind failure on either stops the server
  (exit 1), like v0.1.
- Shutdown: `/healthz` turns 503 when the drain starts. The ops listener closes after the API
  drain and `Scheduler.Close` have returned, so a scrape during the drain still works.
- Implemented in `internal/ops`: `func Handler(metrics http.Handler, draining func() bool) http.Handler`.

## Package Layout

`internal/metrics` is the only package importing the Prometheus client. It uses its own
`prometheus.Registry`, not the global default.

```go
package metrics

type BuildInfo struct{ Version, Revision, GoVersion string }

func New(info BuildInfo) *Metrics           // registers every metric below, plus Go and process collectors

func (m *Metrics) API() api.Observer
func (m *Metrics) Scheduler() scheduler.Observer
func (m *Metrics) GaugesFrom(src func() scheduler.Gauges) // read at every scrape by a custom Collector
func (m *Metrics) Handler() http.Handler                  // for /metrics
```

`internal/app` builds `Metrics` and passes the observers to `api.Config` and `scheduler.New`.
Without an observer (tests, or nil) both packages use a no-op.

## Observer Interfaces

Rules for both interfaces:

- Methods must not block, do I/O or call back into the caller. They may be called with the
  Scheduler's lock held.
- The no-op implementation is exported from each package (`api.NopObserver`,
  `scheduler.NopObserver`).

### API handler

```go
package api

type Observer interface {
    // Once per API request, after the response is written (or the client is gone; status 499
    // is used for a client that disconnected before a response).
    HTTPRequest(route Route, status int, d time.Duration)
    // Once per POST /v1/fetch that reaches the handler.
    Admitted(o AdmissionOutcome)
    // Once per accepted request, when its final result is known (after the blob write).
    FetchFinished(o FetchOutcome)
    // After each blob store call.
    BlobOp(op BlobOp, result BlobResult, bytes int64)
}

type Route string // fetch | blob | blob_meta | other

type AdmissionOutcome struct {
    Result  AdmissionResult      // see admissions_total below
    Backend executor.BackendKind // "" unless Admission built a task
    Cost    executor.CostClass   // "" unless Admission built a task
}

type FetchOutcome struct {
    Profile   string               // task profile name; "default" for the built-in defaults
    Backend   executor.BackendKind
    Cost      executor.CostClass
    State     scheduler.State      // done | failed, as reported to the caller
    Reason    string               // ok | target_error | error class (incl. storage_error, canceled, shutting_down)
    Flags     []scheduler.Flag
    Attempts  int
    QueueWait time.Duration        // FetchResult.QueueWait
    Duration  time.Duration        // Submit → final result, including the blob write
}

type BlobOp string     // put | get | meta
type BlobResult string // ok | exists | not_found | invalid_ref | checksum | too_large | error
```

`FetchOutcome` is also the source of the request summary log line
([logging.md](logging.md#request-summary-line)). `State` and `Reason` are what the caller sees:
a `done` result whose blob write failed is `failed` / `storage_error`.

### Scheduler

```go
package scheduler

type Observer interface {
    // Each attempt start. waited: time in its key's queue for this attempt (Submit or requeue
    // after backoff → start); backoff time is not included.
    Started(t executor.Task, waited time.Duration)
    // Each attempt result, before the retry decision.
    AttemptFinished(t executor.Task, r executor.AttemptResult)
    // A retry was scheduled. reason: the retry.on entry that matched (error class or code).
    Retried(t executor.Task, reason string, delay time.Duration)
    // A key was paused (or its pause extended) from Retry-After.
    Paused(t executor.Task, d time.Duration)
    // A heavy head turned the starvation guard on.
    StarvationGuard()
}

func New(cfg profile.Engine, x Starter, clock Clock, obs Observer) Scheduler // obs nil = NopObserver
```

## Changes to v0.1 Components

- **`scheduler.FetchResult`** gains two fields, filled from the task's attempts:

  ```go
  Attempts  int           // attempts made, ≥ 1 when an attempt started; 0 when removed before the first start
  QueueWait time.Duration // sum of queue time over all attempts, backoff excluded
  ```

- **`(*scheduler.Local).Metrics()` becomes `Gauges()`**: cumulative values move to observer
  calls, the snapshot keeps only current state. It supersedes the Metrics section of
  [scheduler.md](../v0.1/scheduler.md#metrics).

  ```go
  type Gauges struct {
      Queued        map[string]int             // profile → tasks waiting in a key queue
      Delayed       map[string]int             // profile → tasks in retry backoff
      QueueTotal    int                        // queued + delayed, all profiles
      QueueMaxTotal int                        // engine.queue.max_total
      Pools         map[string]PoolUse         // "http", "reader", in weight units
      Inflight      map[executor.CostClass]int // leases held per cost class
      PausedKeys    int                        // keys currently paused
  }
  ```

  It is taken under the Scheduler lock; cost is O(keys + queued tasks), at most
  `max_total` (10,000 by default) per scrape.

- **API handler** calls its observer as defined above; `api.Config` gets `Observer`.

## Metric Catalog

Prefix `fetch_engine_`. Every series with fixed label values (admission results, pools, cost
classes, routes) is created at startup with value 0, so `rate()` works from the first scrape.
Series with a `profile` label appear on first use.

### Requests and outcomes

| Metric | Type | Labels | Meaning | Source |
|---|---|---|---|---|
| `http_requests_total` | counter | `route`, `status` | API responses by route and HTTP status | `HTTPRequest` |
| `http_request_duration_seconds` | histogram | `route` | API request duration | `HTTPRequest` |
| `fetch_results_total` | counter | `profile`, `backend`, `state`, `reason` | Final results of accepted fetches: success (`done/ok`), target error (`done/target_error`), failure (`failed/<class>`) | `FetchFinished` |
| `fetch_flags_total` | counter | `profile`, `flag` | Flags on final results (`target_error`, `session_expired`, `retries_exhausted`, `backend_unavailable`) | `FetchFinished` |
| `fetch_duration_seconds` | histogram | `backend`, `state` | Submit → final result | `FetchFinished` |

### Admission

| Metric | Type | Labels | Meaning | Source |
|---|---|---|---|---|
| `admissions_total` | counter | `result`, `backend`, `cost` | Every fetch request at the door. `result`: `accepted` \| `invalid_request` \| `mode_not_supported` \| `host_forbidden` \| `queue_full` \| `shutting_down`. `backend`/`cost` are `none` when Admission refused before routing | `Admitted` |

`accepted` means `Scheduler.Submit` succeeded. `queue_full` and `shutting_down` (from Submit or
from the drain) are counted here too, so one metric answers "how many requests were let in".

### Scheduler

| Metric | Type | Labels | Meaning | Source |
|---|---|---|---|---|
| `queue_tasks` | gauge | `profile`, `state` (`queued` \| `delayed`) | Tasks waiting now | `Gauges` |
| `queue_capacity_tasks` | gauge | — | `engine.queue.max_total` | `Gauges` |
| `queue_wait_seconds` | histogram | `cost`, `attempt` (`first` \| `retry`) | Queue time per attempt start | `Started` |
| `pool_used_units` | gauge | `pool` | Weight units in use | `Gauges` |
| `pool_capacity_units` | gauge | `pool` | Pool capacity | `Gauges` |
| `inflight_attempts` | gauge | `cost` | Leases held | `Gauges` |
| `paused_keys` | gauge | — | Pacing keys paused by Retry-After now | `Gauges` |
| `retries_total` | counter | `profile`, `reason` | Retries scheduled, by matched `retry.on` entry | `Retried` |
| `retry_delay_seconds` | histogram | — | Backoff delay chosen per retry | `Retried` |
| `pauses_total` | counter | `profile` | Pauses set or extended from Retry-After | `Paused` |
| `starvation_guard_total` | counter | — | Starvation guard activations | `StarvationGuard` |

### Attempts

| Metric | Type | Labels | Meaning | Source |
|---|---|---|---|---|
| `attempts_total` | counter | `backend`, `cost`, `outcome`, `code` | Every attempt. `outcome`: `ok` \| `client_error` \| `server_error` (target answered) or the error class. `code`: `429` \| `503` (exact target status), `other` (any other target status), `none` (no response) | `AttemptFinished` |
| `attempt_duration_seconds` | histogram | `backend`, `cost` | `AttemptResult.Duration` | `AttemptFinished` |

### Blob store

| Metric | Type | Labels | Meaning | Source |
|---|---|---|---|---|
| `blob_operations_total` | counter | `op`, `result` | Blob store calls by result | `BlobOp` |
| `blob_written_bytes_total` | counter | — | Bytes of successful puts | `BlobOp` |

### Build and process

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `build_info` | gauge (always 1) | `version`, `revision`, `go_version` | From [build-deploy.md](build-deploy.md#version-injection) |
| `go_*`, `process_*` | — | — | Standard `collectors.NewGoCollector()` and `NewProcessCollector` |

### Label values

| Label | Values |
|---|---|
| `profile` | profile names from the profile file; `default` for the built-in defaults (a file profile can't be named `default`, admission.md) |
| `backend` | `reader`, `http` (`none` on `admissions_total` only) |
| `cost` | `http`, `light`, `heavy` (`none` on `admissions_total` only) |
| `state` | `done`, `failed` |
| `reason` (fetch) | `ok`, `target_error`, the executor and scheduler error classes, `storage_error` |
| `reason` (retry) | entries of `retry.on` |
| `pool` | `http`, `reader` |
| `route` | `fetch`, `blob`, `blob_meta`, `other` |
| `status` | HTTP status code as a decimal string; `499` for a client gone before a response |
| `code` (attempts) | `429`, `503`, `other`, `none`. Only these two codes are exact: they are the throttling signals, also when the target sends no `Retry-After` |

Cardinality bound: `fetch_results_total` ≤ profiles × 2 backends × ~13 reasons; with 20
profiles about 500 series. No label takes a host, URL, pacing key or request ID.

### Buckets (seconds)

| Histogram | Buckets |
|---|---|
| `queue_wait_seconds`, `retry_delay_seconds` | 0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300 |
| `attempt_duration_seconds` | 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30, 45, 60 |
| `fetch_duration_seconds`, `http_request_duration_seconds` | 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600 |

## Reference Queries

Kept in `deploy/README.md` with the scrape config; listed here so the metrics are checked
against them.

| Question | PromQL |
|---|---|
| Failure ratio (caller-visible, excluding cancels and shutdown) | `sum(rate(fetch_engine_fetch_results_total{state="failed",reason!~"canceled\|shutting_down"}[5m])) / sum(rate(fetch_engine_fetch_results_total[5m]))` |
| Refused at the door, by reason | `sum by (result) (rate(fetch_engine_admissions_total{result!="accepted"}[5m]))` |
| Queue saturation | `sum(fetch_engine_queue_tasks) / fetch_engine_queue_capacity_tasks` |
| p95 queue wait | `histogram_quantile(0.95, sum by (le) (rate(fetch_engine_queue_wait_seconds_bucket{attempt="first"}[5m])))` |
| Reader pool saturation | `fetch_engine_pool_used_units{pool="reader"} / fetch_engine_pool_capacity_units{pool="reader"}` |
| Retry rate by reason | `sum by (profile, reason) (rate(fetch_engine_retries_total[5m]))` |
| Reader down | `rate(fetch_engine_attempts_total{outcome="backend_unavailable"}[5m]) > 0` |
| Targets throttling us | `sum by (backend, code) (rate(fetch_engine_attempts_total{code=~"429\|503"}[5m]))` |

Scrape config snippet:

```yaml
scrape_configs:
  - job_name: fetch-engine
    scrape_interval: 15s
    static_configs:
      - targets: ["<engine host>:9464"]
```

## Errors

| Error | Meaning | What the caller does |
|---|---|---|
| Ops listener bind fails | Port in use or bad address | Startup fails (exit 1); fix `-ops-listen` or use `off` |
| A collector fails during a scrape | Bug | `ContinueOnError` serves the rest; the error is logged at `error` |
| Registration fails at startup (duplicate metric) | Bug | Startup fails (exit 1) |

## Implementation Plan

1. `scheduler.Observer`, `FetchResult.Attempts`/`QueueWait`, `Gauges()`; Scheduler tests
   assert the observer calls with a recording fake (start, attempt, retry, pause, starvation,
   removal before start → `Attempts: 0`).
2. `api.Observer`; handler tests assert exactly one `Admitted` per fetch request and exactly one
   `FetchFinished` per accepted request, on every branch (refusals, queue full, drain, client
   gone, storage error).
3. `internal/metrics`: tests with `prometheus/testutil` (`CollectAndCompare`) for each
   observer method, pre-created zero series, and the gauge collector against a fixed `Gauges`.
4. `internal/ops` and the `-ops-listen` flag in `internal/app`; tests for `/healthz` during
   drain, 404/405, `off`.
5. End to end: run the server, make one fetch of each outcome, and check `/metrics` with the
   reference queries' series present.

## Open Questions

None for now.
