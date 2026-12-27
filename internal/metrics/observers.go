package metrics

import (
	"strconv"
	"time"

	"github.com/Elven9/fetch-engine/internal/api"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

// Values of the attempt label of queue_wait_seconds.
const (
	attemptFirst = "first"
	attemptRetry = "retry"
)

// API returns the observer for the API handler (metrics.md, Observer Interfaces).
func (m *Metrics) API() api.Observer { return apiObserver{m} }

// Scheduler returns the observer for the Scheduler (metrics.md, Observer Interfaces). Its
// methods only update in-memory metrics, so they are safe under the Scheduler lock.
func (m *Metrics) Scheduler() scheduler.Observer { return schedulerObserver{m} }

type apiObserver struct{ m *Metrics }

var _ api.Observer = apiObserver{}

func (o apiObserver) HTTPRequest(route api.Route, status int, d time.Duration) {
	o.m.httpRequests.WithLabelValues(string(route), strconv.Itoa(status)).Inc()
	o.m.httpDuration.WithLabelValues(string(route)).Observe(d.Seconds())
}

// Admitted counts a request at the door; backend and cost are "none" when Admission refused
// before routing.
func (o apiObserver) Admitted(a api.AdmissionOutcome) {
	o.m.admissions.WithLabelValues(string(a.Result), orNone(string(a.Backend)), orNone(string(a.Cost))).Inc()
}

func (o apiObserver) FetchFinished(f api.FetchOutcome) {
	o.m.fetchResults.WithLabelValues(f.Profile, string(f.Backend), string(f.State), f.Reason).Inc()
	for _, fl := range f.Flags {
		o.m.fetchFlags.WithLabelValues(f.Profile, string(fl)).Inc()
	}
	o.m.fetchDuration.WithLabelValues(string(f.Backend), string(f.State)).Observe(f.Duration.Seconds())
}

// BlobOp counts a blob store call; the bytes of a successful put are added to
// blob_written_bytes_total.
func (o apiObserver) BlobOp(op api.BlobOp, result api.BlobResult, bytes int64) {
	o.m.blobOps.WithLabelValues(string(op), string(result)).Inc()
	if op == api.BlobPut && result == api.BlobOK && bytes > 0 {
		o.m.blobWrittenBytes.Add(float64(bytes))
	}
}

type schedulerObserver struct{ m *Metrics }

var _ scheduler.Observer = schedulerObserver{}

// Started observes the queue wait; attempt is "first" for Attempt 1 and "retry" after.
func (o schedulerObserver) Started(t executor.Task, waited time.Duration) {
	attempt := attemptRetry
	if t.Attempt <= 1 {
		attempt = attemptFirst
	}
	o.m.queueWait.WithLabelValues(string(t.Cost), attempt).Observe(waited.Seconds())
}

// AttemptFinished counts the attempt by outcome and code (metrics.md, Attempts).
func (o schedulerObserver) AttemptFinished(t executor.Task, r executor.AttemptResult) {
	backend := r.Backend
	if backend == "" {
		backend = t.Backend
	}
	o.m.attempts.WithLabelValues(string(backend), string(t.Cost), attemptOutcome(r), attemptCode(r.Target.Code)).Inc()
	o.m.attemptDuration.WithLabelValues(string(backend), string(t.Cost)).Observe(r.Duration.Seconds())
}

func (o schedulerObserver) Retried(t executor.Task, reason string, delay time.Duration) {
	o.m.retries.WithLabelValues(profileName(t), reason).Inc()
	o.m.retryDelay.Observe(delay.Seconds())
}

func (o schedulerObserver) Paused(t executor.Task, _ time.Duration) {
	o.m.pauses.WithLabelValues(profileName(t)).Inc()
}

func (o schedulerObserver) StarvationGuard() { o.m.starvationGuard.Inc() }

// attemptOutcome is the error class when the attempt failed, else the target's class; a
// response of unknown class (Reader 2xx/3xx) is ok.
func attemptOutcome(r executor.AttemptResult) string {
	if r.Err != nil {
		return string(r.Err.Class)
	}
	switch r.Target.Class {
	case executor.TargetClientError, executor.TargetServerError:
		return string(r.Target.Class)
	default:
		return string(executor.TargetOK)
	}
}

// attemptCode keeps the throttling statuses 429 and 503 exact; any other status is "other",
// and no status is "none".
func attemptCode(code int) string {
	switch code {
	case 0:
		return labelNone
	case 429, 503:
		return strconv.Itoa(code)
	default:
		return "other"
	}
}

// profileName is the task's profile name; profile.DefaultName when it has none.
func profileName(t executor.Task) string {
	if t.Profile == nil || t.Profile.Name == "" {
		return profile.DefaultName
	}
	return t.Profile.Name
}

func orNone(v string) string {
	if v == "" {
		return labelNone
	}
	return v
}
