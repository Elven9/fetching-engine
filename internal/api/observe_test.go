package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/admission"
	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

func TestEveryFetchRequestIsAdmittedExactlyOnce(t *testing.T) {
	httpTask := AdmissionOutcome{Backend: executor.BackendHTTP, Cost: executor.CostHTTP}
	for _, tc := range []struct {
		name   string
		setup  func(h *harness)
		body   string
		want   AdmissionOutcome
		status int
		level  string
	}{
		{"malformed JSON", nil, "{", AdmissionOutcome{Result: AdmissionInvalidRequest}, 400, "INFO"},
		{"unsupported mode", nil, `{"url":"https://example.com/","mode":"versioned"}`, AdmissionOutcome{Result: AdmissionModeNotSupported}, 400, "INFO"},
		{"bad body encoding", nil, `{"url":"https://example.com/","body_encoding":"hex"}`, AdmissionOutcome{Result: AdmissionInvalidRequest}, 400, "INFO"},
		{"admission invalid request", func(h *harness) {
			h.adm.err = &admission.Error{Code: admission.ErrInvalidRequest, Field: "profile", Msg: "unknown profile"}
		}, simpleFetch, AdmissionOutcome{Result: AdmissionInvalidRequest}, 400, "INFO"},
		{"host forbidden", func(h *harness) {
			h.adm.err = &admission.Error{Code: admission.ErrHostForbidden, Field: "url", Msg: "private address"}
		}, simpleFetch, AdmissionOutcome{Result: AdmissionHostForbidden}, 403, "INFO"},
		{"queue full", func(h *harness) { h.sched.submit = refuses(scheduler.ErrQueueFull) },
			simpleFetch, AdmissionOutcome{Result: AdmissionQueueFull, Backend: httpTask.Backend, Cost: httpTask.Cost}, 429, "WARN"},
		{"scheduler closed", func(h *harness) { h.sched.submit = refuses(scheduler.ErrClosed) },
			simpleFetch, AdmissionOutcome{Result: AdmissionShuttingDown, Backend: httpTask.Backend, Cost: httpTask.Cost}, 503, "INFO"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness("")
			if tc.setup != nil {
				tc.setup(h)
			}

			rec := h.fetch(tc.body)

			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.status, rec.Body)
			}
			_, admitted, finished, _ := h.obs.calls()
			if !reflect.DeepEqual(admitted, []AdmissionOutcome{tc.want}) {
				t.Errorf("Admitted calls = %+v, want [%+v]", admitted, tc.want)
			}
			if len(finished) != 0 {
				t.Errorf("FetchFinished called %d times for a refused request", len(finished))
			}
			refused := h.logs.lines(t, "fetch refused")
			if len(refused) != 1 {
				t.Fatalf("%d fetch refused lines, want 1; logs %s", len(refused), h.logs)
			}
			if refused[0]["level"] != tc.level || refused[0]["status"] != float64(tc.status) || refused[0]["code"] != string(tc.want.Result) {
				t.Errorf("fetch refused line = %v", refused[0])
			}
			if n := len(h.logs.lines(t, "fetch finished")); n != 0 {
				t.Errorf("%d fetch finished lines for a refused request", n)
			}
		})
	}
}

func TestAcceptedRequestIsAdmittedWithItsBackendAndCost(t *testing.T) {
	h := newHarness("")

	h.fetch(simpleFetch)

	_, admitted, _, _ := h.obs.calls()
	want := []AdmissionOutcome{{Result: AdmissionAccepted, Backend: executor.BackendHTTP, Cost: executor.CostHTTP}}
	if !reflect.DeepEqual(admitted, want) {
		t.Errorf("Admitted calls = %+v, want %+v", admitted, want)
	}
}

func TestUnexpectedInternalErrorsAreNotCountedAtTheDoor(t *testing.T) {
	for name, setup := range map[string]func(h *harness){
		"admission error": func(h *harness) { h.adm.err = errors.New("boom") },
		"submit error":    func(h *harness) { h.sched.submit = refuses(errors.New("boom")) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness("")
			setup(h)

			wantError(t, h.fetch(simpleFetch), http.StatusInternalServerError, codeInternal, "")

			if _, admitted, finished, _ := h.obs.calls(); len(admitted) != 0 || len(finished) != 0 {
				t.Errorf("Admitted %+v, FetchFinished %+v; want none", admitted, finished)
			}
		})
	}
}

func TestEveryAcceptedRequestFinishesExactlyOnce(t *testing.T) {
	failed := scheduler.FetchResult{
		State: scheduler.StateFailed, Backend: executor.BackendHTTP,
		Target: executor.TargetStatus{Class: executor.TargetUnknown},
		Err:    executor.NewError(executor.ClassTargetTimeout, "headers timeout"),
	}
	targetError := doneResult(textContent("nope"))
	targetError.Target = executor.TargetStatus{Class: executor.TargetClientError, Code: 404}
	targetError.Flags = []scheduler.Flag{scheduler.FlagTargetError}
	noContent := doneResult(nil)
	for _, tc := range []struct {
		name   string
		setup  func(h *harness)
		body   string
		status int
		state  scheduler.State
		reason string
	}{
		{"done", nil, simpleFetch, 200, scheduler.StateDone, "ok"},
		{"done stored", nil, `{"url":"https://example.com/","mode":"stored"}`, 200, scheduler.StateDone, "ok"},
		{"target error", func(h *harness) { h.sched.submit = returns(targetError) }, simpleFetch, 200, scheduler.StateDone, "target_error"},
		{"failed", func(h *harness) { h.sched.submit = returns(failed) }, simpleFetch, 200, scheduler.StateFailed, "target_timeout"},
		{"scheduler shutting down", func(h *harness) {
			h.sched.submit = returns(scheduler.FetchResult{State: scheduler.StateFailed, Err: executor.NewError(executor.ClassShuttingDown, "closing")})
		}, simpleFetch, 503, scheduler.StateFailed, "shutting_down"},
		{"channel closed without result", func(h *harness) {
			h.sched.submit = func(context.Context, executor.Task) (<-chan scheduler.FetchResult, error) {
				ch := make(chan scheduler.FetchResult)
				close(ch)
				return ch, nil
			}
		}, simpleFetch, 500, scheduler.StateFailed, "internal"},
		{"done without content", func(h *harness) { h.sched.submit = returns(noContent) }, simpleFetch, 500, scheduler.StateFailed, "internal"},
		{"already stored", func(h *harness) { h.store.putErrs = []error{blob.ErrExists} },
			`{"url":"https://example.com/","mode":"stored"}`, 409, scheduler.StateFailed, "storage_error"},
		{"storage error", func(h *harness) { h.store.putErrs = []error{errors.New("disk full"), errors.New("disk full")} },
			`{"url":"https://example.com/","mode":"stored"}`, 200, scheduler.StateFailed, "storage_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness("")
			if tc.setup != nil {
				tc.setup(h)
			}

			rec := h.fetch(tc.body)

			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.status, rec.Body)
			}
			reqs, admitted, finished, _ := h.obs.calls()
			if len(admitted) != 1 || admitted[0].Result != AdmissionAccepted {
				t.Errorf("Admitted calls = %+v, want one accepted", admitted)
			}
			if len(finished) != 1 {
				t.Fatalf("FetchFinished called %d times, want 1", len(finished))
			}
			if finished[0].State != tc.state || finished[0].Reason != tc.reason {
				t.Errorf("FetchFinished = %+v, want %s/%s", finished[0], tc.state, tc.reason)
			}
			lines := h.logs.lines(t, "fetch finished")
			if len(lines) != 1 {
				t.Fatalf("%d fetch finished lines, want 1; logs %s", len(lines), h.logs)
			}
			l := lines[0]
			if l["level"] != "INFO" || l["status"] != float64(tc.status) || l["state"] != string(tc.state) || l["reason"] != tc.reason {
				t.Errorf("fetch finished line = %v", l)
			}
			if !reflect.DeepEqual(reqs, []httpRequestCall{{RouteFetch, tc.status}}) {
				t.Errorf("HTTPRequest calls = %+v", reqs)
			}
		})
	}
}

func TestClientGoneFinishesAsCanceledWithStatus499(t *testing.T) {
	h := newHarness("")
	queued := make(chan struct{})
	h.sched.submit = blocksUntilCanceled(queued, nil, scheduler.FetchResult{})

	serveCancelable(t, h, simpleFetch, queued)

	reqs, _, finished, _ := h.obs.calls()
	if len(finished) != 1 || finished[0].State != scheduler.StateFailed || finished[0].Reason != "canceled" {
		t.Errorf("FetchFinished calls = %+v, want one failed/canceled", finished)
	}
	if !reflect.DeepEqual(reqs, []httpRequestCall{{RouteFetch, StatusClientGone}}) {
		t.Errorf("HTTPRequest calls = %+v, want one fetch/499", reqs)
	}
	lines := h.logs.lines(t, "fetch finished")
	if len(lines) != 1 || lines[0]["status"] != float64(499) || lines[0]["reason"] != "canceled" {
		t.Errorf("fetch finished lines = %v", lines)
	}
	if strings.Contains(h.logs.String(), "client gone") {
		t.Errorf("v0.1 client gone line is still logged: %s", h.logs)
	}
}

func TestDrainCancelledRequestFinishesAsShuttingDown(t *testing.T) {
	h := newHarness("")
	started := make(chan struct{})
	h.sched.submit = blocksUntilCanceled(started, nil, scheduler.FetchResult{})
	base, _ := serve(t, h)
	resp := postAsync(base, `{"url":"https://example.com/","mode":"stored"}`)
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_ = h.srv.Shutdown(ctx)
	if r := <-resp; r.status != http.StatusServiceUnavailable {
		t.Fatalf("response = %+v, want 503", r)
	}

	reqs, _, finished, _ := h.obs.calls()
	if len(finished) != 1 || finished[0].State != scheduler.StateFailed || finished[0].Reason != "shutting_down" {
		t.Errorf("FetchFinished calls = %+v, want one failed/shutting_down", finished)
	}
	if !reflect.DeepEqual(reqs, []httpRequestCall{{RouteFetch, http.StatusServiceUnavailable}}) {
		t.Errorf("HTTPRequest calls = %+v", reqs)
	}
	lines := h.logs.lines(t, "fetch finished")
	if len(lines) != 1 || lines[0]["status"] != float64(503) || lines[0]["reason"] != "shutting_down" {
		t.Errorf("fetch finished lines = %v", lines)
	}
	if strings.Contains(h.logs.String(), "request cancelled by drain") {
		t.Errorf("v0.1 drain line is still logged: %s", h.logs)
	}
}

func TestFetchRefusedByTheDrainIsAdmittedAsShuttingDown(t *testing.T) {
	h := newHarness("")
	h.srv.beginDrain()

	wantError(t, h.fetch(simpleFetch), http.StatusServiceUnavailable, codeShuttingDown, "")
	h.do(http.MethodGet, "/v1/blobs/x", "", nil)

	reqs, admitted, finished, _ := h.obs.calls()
	if !reflect.DeepEqual(admitted, []AdmissionOutcome{{Result: AdmissionShuttingDown}}) || len(finished) != 0 {
		t.Errorf("Admitted %+v, FetchFinished %+v; want one shutting_down and no finish", admitted, finished)
	}
	want := []httpRequestCall{{RouteFetch, 503}, {RouteBlob, 503}}
	if !reflect.DeepEqual(reqs, want) {
		t.Errorf("HTTPRequest calls = %+v, want %+v", reqs, want)
	}
	if n := len(h.logs.lines(t, "fetch refused")); n != 1 {
		t.Errorf("%d fetch refused lines, want 1", n)
	}
}

func TestSummaryLineCarriesTheRequestFields(t *testing.T) {
	h := newHarness("")
	h.adm.build = func(req admission.FetchRequest) (executor.Task, error) {
		return executor.Task{RequestID: req.RequestID, Attempt: 1, URL: req.URL, Method: "POST",
			Backend: executor.BackendReader, Cost: executor.CostLight, Profile: &profile.Profile{Name: "mops"}}, nil
	}
	res := doneResult(textContent("not found"))
	res.Backend = executor.BackendReader
	res.Target = executor.TargetStatus{Class: executor.TargetClientError, Code: 404}
	res.Flags = []scheduler.Flag{scheduler.FlagTargetError}
	res.Attempts = 2
	res.QueueWait = 1500 * time.Millisecond
	h.sched.submit = returns(res)

	rec := h.fetch(`{"url":"https://mops.twse.com.tw/mops/web/t05st01","method":"POST","mode":"stored"}`)

	id := decodeMap(t, rec.Body.Bytes())["request_id"]
	lines := h.logs.lines(t, "fetch finished")
	if len(lines) != 1 {
		t.Fatalf("%d fetch finished lines, want 1", len(lines))
	}
	got := lines[0]
	if _, ok := got["duration_ms"].(float64); !ok {
		t.Errorf("duration_ms = %v, want a number", got["duration_ms"])
	}
	for _, k := range []string{"time", "duration_ms"} {
		delete(got, k)
	}
	want := map[string]any{
		"level": "INFO", "msg": "fetch finished", "request_id": id,
		"host": "mops.twse.com.tw", "path": "/mops/web/t05st01", "method": "POST", "mode": "stored",
		"profile": "mops", "backend": "reader", "cost": "light", "status": float64(200),
		"state": "done", "reason": "target_error", "flags": []any{"target_error"},
		"target_class": "client_error", "target_code": float64(404), "attempts": float64(2),
		"queue_wait_ms": float64(1500), "bytes": float64(len("not found")),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("summary line =\n%v\nwant\n%v", got, want)
	}

	_, _, finished, _ := h.obs.calls()
	o := finished[0]
	if o.Profile != "mops" || o.Backend != executor.BackendReader || o.Cost != executor.CostLight ||
		o.Attempts != 2 || o.QueueWait != 1500*time.Millisecond || !reflect.DeepEqual(o.Flags, res.Flags) || o.Duration <= 0 {
		t.Errorf("FetchOutcome = %+v", o)
	}
}

func TestSummaryLineOmitsEmptyFlagsAndBytesWhenFailed(t *testing.T) {
	h := newHarness("")
	h.sched.submit = returns(scheduler.FetchResult{State: scheduler.StateFailed, Backend: executor.BackendHTTP,
		Err: executor.NewError(executor.ClassTargetUnreachable, "dns")})

	h.fetch(simpleFetch)

	l := h.logs.lines(t, "fetch finished")[0]
	for _, k := range []string{"flags", "bytes"} {
		if v, ok := l[k]; ok {
			t.Errorf("%s = %v, want omitted", k, v)
		}
	}
}

func TestBuiltInDefaultsAreReportedAsTheDefaultProfile(t *testing.T) {
	h := newHarness("")

	h.fetch(simpleFetch)

	_, _, finished, _ := h.obs.calls()
	if finished[0].Profile != profile.DefaultName {
		t.Errorf("Profile = %q, want %q", finished[0].Profile, profile.DefaultName)
	}
}

func TestLogsNeverContainTheQueryStringOrToken(t *testing.T) {
	const target = `https://user:pw@example.com/data.csv?token=s3cret#frag`
	h := newHarness("api-token")
	auth := http.Header{"Authorization": {"Bearer api-token"}}

	h.do(http.MethodPost, "/v1/fetch", `{"url":"`+target+`"}`, auth)
	h.adm.err = &admission.Error{Code: admission.ErrHostForbidden, Field: "url", Msg: "private address"}
	h.do(http.MethodPost, "/v1/fetch", `{"url":"`+target+`"}`, auth)

	logs := h.logs.String()
	for _, secret := range []string{"s3cret", "token=", "frag", "pw@", "api-token"} {
		if strings.Contains(logs, secret) {
			t.Errorf("logs contain %q: %s", secret, logs)
		}
	}
	for _, msg := range []string{"fetch finished", "fetch refused"} {
		lines := h.logs.lines(t, msg)
		if len(lines) != 1 || lines[0]["host"] != "example.com" || lines[0]["path"] != "/data.csv" {
			t.Errorf("%s lines = %v, want host and path only", msg, lines)
		}
	}
}

func TestQueueFullRefusalIsAWarningWithRetryAfter(t *testing.T) {
	h := newHarness("")
	h.sched.submit = refuses(&scheduler.QueueFullError{RetryAfter: 2100 * time.Millisecond})

	h.fetch(simpleFetch)

	l := h.logs.lines(t, "fetch refused")[0]
	if l["level"] != "WARN" || l["retry_after_ms"] != float64(2100) || l["code"] != codeQueueFull {
		t.Errorf("fetch refused line = %v", l)
	}
	if id, _ := l["request_id"].(string); id == "" {
		t.Errorf("request_id missing: %v", l)
	}
}

func TestInvalidRequestRefusalIsInfoWithItsField(t *testing.T) {
	h := newHarness("")

	h.fetch(`{"url":"https://example.com/a?q=1","body_encoding":"hex"}`)

	l := h.logs.lines(t, "fetch refused")[0]
	want := map[string]any{"level": "INFO", "status": float64(400), "code": codeInvalidRequest,
		"field": "body_encoding", "host": "example.com", "path": "/a"}
	for k, v := range want {
		if l[k] != v {
			t.Errorf("%s = %v, want %v", k, l[k], v)
		}
	}
	if _, ok := l["retry_after_ms"]; ok {
		t.Errorf("retry_after_ms set on a non-queue_full refusal: %v", l)
	}
}

func TestHTTPRequestIsObservedOncePerRequestWithItsRoute(t *testing.T) {
	h := newHarness("")
	ref := storeOne(t, h)

	h.do(http.MethodGet, "/v1/blobs/"+ref, "", nil)
	h.do(http.MethodGet, "/v1/blobs/"+ref+"/meta", "", nil)
	h.do(http.MethodGet, "/v1/nothing", "", nil)
	h.do(http.MethodPut, "/v1/fetch", "", nil)

	reqs, _, _, _ := h.obs.calls()
	want := []httpRequestCall{
		{RouteFetch, 200}, {RouteBlob, 200}, {RouteBlobMeta, 200}, {RouteOther, 404}, {RouteOther, 405},
	}
	if !reflect.DeepEqual(reqs, want) {
		t.Errorf("HTTPRequest calls = %+v, want %+v", reqs, want)
	}
}

func TestUnauthorizedRequestIsObservedOnItsRoute(t *testing.T) {
	h := newHarness("s3cret")

	h.fetch(simpleFetch)

	reqs, admitted, _, _ := h.obs.calls()
	if !reflect.DeepEqual(reqs, []httpRequestCall{{RouteFetch, 401}}) || len(admitted) != 0 {
		t.Errorf("HTTPRequest %+v, Admitted %+v", reqs, admitted)
	}
}

func TestBlobStoreCallsAreObserved(t *testing.T) {
	h := newHarness("")
	h.store.putErrs = []error{errors.New("hiccup")}
	ref := storeOne(t, h)
	h.do(http.MethodGet, "/v1/blobs/"+ref, "", nil)
	h.do(http.MethodGet, "/v1/blobs/nope/meta", "", nil)
	h.store.getErr = blob.ErrInvalidRef
	h.do(http.MethodGet, "/v1/blobs/...", "", nil)
	h.store.getErr = errors.New("io error")
	h.do(http.MethodGet, "/v1/blobs/x/meta", "", nil)
	h.store.putErrs = []error{blob.ErrExists}
	h.fetch(`{"url":"https://example.com/","mode":"stored"}`)

	_, _, _, got := h.obs.calls()
	want := []blobOpCall{
		{BlobPut, BlobError, 0}, {BlobPut, BlobOK, 8},
		{BlobGet, BlobOK, 0},
		{BlobMeta, BlobNotFound, 0},
		{BlobGet, BlobInvalidRef, 0},
		{BlobMeta, BlobError, 0},
		{BlobPut, BlobExists, 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("BlobOp calls =\n%+v\nwant\n%+v", got, want)
	}
}

func TestBlobErrorsMapToBlobResults(t *testing.T) {
	for err, want := range map[error]BlobResult{
		nil:                BlobOK,
		blob.ErrExists:     BlobExists,
		blob.ErrNotFound:   BlobNotFound,
		blob.ErrInvalidRef: BlobInvalidRef,
		blob.ErrChecksum:   BlobChecksum,
		blob.ErrTooLarge:   BlobTooLarge,
		errors.New("x"):    BlobError,
	} {
		if got := blobResult(err); got != want {
			t.Errorf("blobResult(%v) = %q, want %q", err, got, want)
		}
	}
}

func TestFailureLinesUseTheErrorKey(t *testing.T) {
	h := newHarness("")
	h.store.putErrs = []error{errors.New("disk full"), errors.New("disk full")}
	h.fetch(`{"url":"https://example.com/","mode":"stored"}`)
	h.store.getErr = errors.New("io error")
	h.do(http.MethodGet, "/v1/blobs/x", "", nil)

	for msg, level := range map[string]string{
		"blob put failed, retrying once": "WARN",
		"blob put failed":                "ERROR",
		"blob store failed":              "ERROR",
	} {
		lines := h.logs.lines(t, msg)
		if len(lines) != 1 {
			t.Errorf("%d %q lines, want 1", len(lines), msg)
			continue
		}
		if _, ok := lines[0]["err"]; ok || lines[0]["error"] == nil || lines[0]["level"] != level {
			t.Errorf("%q line = %v, want level %s and an error key", msg, lines[0], level)
		}
	}
}

func TestObservedResponseWriterStillFlushes(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &statusWriter{ResponseWriter: rec}

	if err := http.NewResponseController(w).Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if !rec.Flushed || w.status != http.StatusOK {
		t.Errorf("flushed %v, status %d", rec.Flushed, w.status)
	}
}

func TestNilObserverIsANop(t *testing.T) {
	h := newHarness("")
	h.srv = New(Config{Admission: h.adm, Scheduler: h.sched, Blobs: h.store})

	if rec := h.fetch(simpleFetch); rec.Code != http.StatusOK {
		t.Errorf("status %d; body %s", rec.Code, rec.Body)
	}
}
