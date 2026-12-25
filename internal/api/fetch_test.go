package api

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/Elven9/fetch-engine/internal/admission"
	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

const simpleFetch = `{"url":"https://example.com/data.csv"}`

func TestTransientTextResultIsReturnedInlineAsUTF8(t *testing.T) {
	h := newHarness("")
	c := textContent("date,open\n1,2\n")
	h.sched.submit = returns(doneResult(c))

	rec := h.fetch(simpleFetch)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body %s", rec.Code, rec.Body)
	}
	got := decodeMap(t, rec.Body.Bytes())
	id, _ := got["request_id"].(string)
	want := map[string]any{
		"request_id": id,
		"state":      "done",
		"flags":      []any{},
		"backend":    "http",
		"target":     map[string]any{"class": "ok", "code": float64(200)},
		"final_url":  "https://example.com/final.csv",
		"content": map[string]any{
			"type": c.Type, "size": float64(c.Size), "sha256": c.SHA256,
			"encoding": "utf8", "data": "date,open\n1,2\n",
		},
		"blob":  nil,
		"error": nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("response =\n%v\nwant\n%v", got, want)
	}
}

func TestTransientBinaryResultIsBase64(t *testing.T) {
	h := newHarness("")
	data := []byte{0x89, 'P', 'N', 'G', 0x00, 0xff}
	h.sched.submit = returns(doneResult(&executor.Content{Type: "image/png", Size: int64(len(data)), SHA256: "x", Data: data}))

	got := decodeMap(t, h.fetch(simpleFetch).Body.Bytes())

	content := got["content"].(map[string]any)
	if content["encoding"] != "base64" || content["data"] != base64.StdEncoding.EncodeToString(data) {
		t.Errorf("content = %v, want base64 of the bytes", content)
	}
	if content["type"] != "image/png" {
		t.Errorf("content.type = %v", content["type"])
	}
}

func TestModeDefaultsToTransient(t *testing.T) {
	h := newHarness("")

	got := decodeMap(t, h.fetch(simpleFetch).Body.Bytes())

	if got["content"].(map[string]any)["data"] == nil || got["blob"] != nil || h.store.putCount() != 0 {
		t.Errorf("expected inline content and nothing stored; got %v, %d puts", got, h.store.putCount())
	}
}

func TestFailedResultHasNullContentAndBlob(t *testing.T) {
	h := newHarness("")
	h.sched.submit = returns(scheduler.FetchResult{
		State:   scheduler.StateFailed,
		Flags:   []scheduler.Flag{scheduler.FlagRetriesExhausted},
		Backend: executor.BackendReader,
		Target:  executor.TargetStatus{Class: executor.TargetUnknown},
		Err:     executor.NewError(executor.ClassTargetTimeout, "headers timeout"),
	})

	rec := h.fetch(`{"url":"https://example.com/","mode":"stored"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body %s", rec.Code, rec.Body)
	}
	got := decodeMap(t, rec.Body.Bytes())
	if got["state"] != "failed" || got["content"] != nil || got["blob"] != nil || got["final_url"] != nil {
		t.Errorf("response = %v, want failed with null content, blob, final_url", got)
	}
	if !reflect.DeepEqual(got["error"], map[string]any{"class": "target_timeout", "message": "headers timeout"}) {
		t.Errorf("error = %v", got["error"])
	}
	if !reflect.DeepEqual(got["flags"], []any{"retries_exhausted"}) {
		t.Errorf("flags = %v", got["flags"])
	}
	if got["backend"] != "reader" || !reflect.DeepEqual(got["target"], map[string]any{"class": "unknown", "code": float64(0)}) {
		t.Errorf("backend/target = %v / %v", got["backend"], got["target"])
	}
	if h.store.putCount() != 0 {
		t.Error("a failed result was stored")
	}
}

func TestTargetErrorIsA200WithItsFlag(t *testing.T) {
	h := newHarness("")
	res := doneResult(textContent("not found"))
	res.Target = executor.TargetStatus{Class: executor.TargetClientError, Code: 404}
	res.Flags = []scheduler.Flag{scheduler.FlagTargetError, scheduler.FlagSessionExpired}
	h.sched.submit = returns(res)

	rec := h.fetch(simpleFetch)

	got := decodeMap(t, rec.Body.Bytes())
	if rec.Code != http.StatusOK || got["state"] != "done" {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body)
	}
	if !reflect.DeepEqual(got["flags"], []any{"target_error", "session_expired"}) {
		t.Errorf("flags = %v", got["flags"])
	}
}

func TestRequestIDIsAULIDSharedWithAdmission(t *testing.T) {
	h := newHarness("")

	got := decodeMap(t, h.fetch(simpleFetch).Body.Bytes())

	id := got["request_id"].(string)
	if _, err := ulid.ParseStrict(id); err != nil {
		t.Errorf("request_id %q is not a ULID: %v", id, err)
	}
	if h.adm.last(t).RequestID != id {
		t.Errorf("admission got request ID %q, response has %q", h.adm.last(t).RequestID, id)
	}
}

func TestRequestFieldsArePassedToAdmission(t *testing.T) {
	h := newHarness("")

	h.fetch(`{"url":"https://example.com/api","method":"POST","headers":{"accept":"application/json"},
		"body":"a=1","body_encoding":"utf8","profile":"mops"}`)

	got := h.adm.last(t)
	want := admission.FetchRequest{
		RequestID: got.RequestID,
		URL:       "https://example.com/api",
		Method:    "POST",
		Header:    http.Header{"Accept": {"application/json"}},
		Body:      []byte("a=1"),
		Profile:   "mops",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("admission request = %+v, want %+v", got, want)
	}
}

func TestHeaderValuesMayBeStringArrays(t *testing.T) {
	h := newHarness("")

	h.fetch(`{"url":"https://example.com/","headers":{"X-Tag":["a","b"],"Accept":"text/csv"}}`)

	want := http.Header{"X-Tag": {"a", "b"}, "Accept": {"text/csv"}}
	if got := h.adm.last(t).Header; !reflect.DeepEqual(got, want) {
		t.Errorf("header = %v, want %v", got, want)
	}
}

func TestInvalidHeadersAreInvalidRequest(t *testing.T) {
	for _, body := range []string{
		`{"url":"https://example.com/","headers":["Accept"]}`,
		`{"url":"https://example.com/","headers":{"Accept":1}}`,
		`{"url":"https://example.com/","headers":{"Accept":null}}`,
	} {
		h := newHarness("")
		wantError(t, h.fetch(body), http.StatusBadRequest, codeInvalidRequest, "headers")
	}
}

func TestBase64BodyIsDecoded(t *testing.T) {
	h := newHarness("")
	raw := []byte{0, 1, 2, 0xfe}

	h.fetch(`{"url":"https://example.com/","method":"POST","body_encoding":"base64","body":"` + base64.StdEncoding.EncodeToString(raw) + `"}`)

	if got := h.adm.last(t).Body; !reflect.DeepEqual(got, raw) {
		t.Errorf("body = %v, want %v", got, raw)
	}
}

func TestInvalidBase64BodyIsInvalidRequestOnBody(t *testing.T) {
	h := newHarness("")

	rec := h.fetch(`{"url":"https://example.com/","body_encoding":"base64","body":"not base64!"}`)

	wantError(t, rec, http.StatusBadRequest, codeInvalidRequest, "body")
}

func TestUnknownBodyEncodingIsInvalidRequest(t *testing.T) {
	h := newHarness("")

	rec := h.fetch(`{"url":"https://example.com/","body_encoding":"hex","body":"00"}`)

	wantError(t, rec, http.StatusBadRequest, codeInvalidRequest, "body_encoding")
}

func TestUnsupportedModeIsModeNotSupported(t *testing.T) {
	for _, m := range []string{"versioned", "cached", "STORED"} {
		t.Run(m, func(t *testing.T) {
			h := newHarness("")

			rec := h.fetch(`{"url":"https://example.com/","mode":"` + m + `"}`)

			wantError(t, rec, http.StatusBadRequest, codeModeNotSupported, "mode")
			if len(h.adm.reqs) != 0 {
				t.Error("admission was called for an unsupported mode")
			}
		})
	}
}

func TestMalformedJSONIsInvalidRequest(t *testing.T) {
	for _, body := range []string{`{"url":`, `not json`, `[]`, `"x"`, ``} {
		h := newHarness("")
		wantError(t, h.fetch(body), http.StatusBadRequest, codeInvalidRequest, "")
		if h.sched.submitted() != 0 {
			t.Errorf("body %q was submitted", body)
		}
	}
}

func TestUnknownFieldIsInvalidRequest(t *testing.T) {
	h := newHarness("")

	rec := h.fetch(`{"url":"https://example.com/","output":"markdown"}`)

	wantError(t, rec, http.StatusBadRequest, codeInvalidRequest, "output")
}

func TestWrongFieldTypeIsInvalidRequestOnThatField(t *testing.T) {
	h := newHarness("")

	rec := h.fetch(`{"url":42}`)

	wantError(t, rec, http.StatusBadRequest, codeInvalidRequest, "url")
}

func TestTrailingDataAfterTheObjectIsInvalidRequest(t *testing.T) {
	h := newHarness("")

	rec := h.fetch(simpleFetch + `{"url":"https://other.example/"}`)

	wantError(t, rec, http.StatusBadRequest, codeInvalidRequest, "")
}

func TestRequestBodyOverOneMBIsInvalidRequest(t *testing.T) {
	h := newHarness("")
	body := `{"url":"https://example.com/","method":"POST","body":"` + strings.Repeat("a", maxRequestBody) + `"}`

	rec := h.fetch(body)

	wantError(t, rec, http.StatusBadRequest, codeInvalidRequest, "")
	if len(h.adm.reqs) != 0 {
		t.Error("an oversized request reached admission")
	}
}

func TestRequestBodyOfExactlyOneMBIsAccepted(t *testing.T) {
	h := newHarness("")
	prefix, suffix := `{"url":"https://example.com/","method":"POST","body":"`, `"}`
	body := prefix + strings.Repeat("a", maxRequestBody-len(prefix)-len(suffix)) + suffix

	rec := h.fetch(body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body %.200s", rec.Code, rec.Body)
	}
}

func TestAdmissionInvalidRequestIs400WithField(t *testing.T) {
	h := newHarness("")
	h.adm.err = &admission.Error{Code: admission.ErrInvalidRequest, Field: "profile", Msg: "unknown profile \"nope\""}

	rec := h.fetch(`{"url":"https://example.com/","profile":"nope"}`)

	wantError(t, rec, http.StatusBadRequest, codeInvalidRequest, "profile")
	if !strings.Contains(rec.Body.String(), "unknown profile") {
		t.Errorf("message lost: %s", rec.Body)
	}
	if h.sched.submitted() != 0 {
		t.Error("a refused request was submitted")
	}
}

func TestAdmissionHostForbiddenIs403(t *testing.T) {
	h := newHarness("")
	h.adm.err = &admission.Error{Code: admission.ErrHostForbidden, Field: "url", Msg: "private address"}

	rec := h.fetch(`{"url":"http://127.0.0.1/"}`)

	wantError(t, rec, http.StatusForbidden, codeHostForbidden, "")
	if h.sched.submitted() != 0 {
		t.Error("a forbidden request was submitted")
	}
}

func TestUnexpectedAdmissionErrorIsInternal(t *testing.T) {
	h := newHarness("")
	h.adm.err = errors.New("boom")

	wantError(t, h.fetch(simpleFetch), http.StatusInternalServerError, codeInternal, "")
}

func TestQueueFullIs429WithRetryAfterRoundedUp(t *testing.T) {
	h := newHarness("")
	h.sched.submit = refuses(&scheduler.QueueFullError{RetryAfter: 2100 * time.Millisecond})

	rec := h.fetch(simpleFetch)

	wantError(t, rec, http.StatusTooManyRequests, codeQueueFull, "")
	if got := rec.Header().Get("Retry-After"); got != "3" {
		t.Errorf("Retry-After = %q, want 3", got)
	}
}

func TestQueueFullWithoutADelayRetriesAfterOneSecond(t *testing.T) {
	h := newHarness("")
	h.sched.submit = refuses(scheduler.ErrQueueFull)

	rec := h.fetch(simpleFetch)

	wantError(t, rec, http.StatusTooManyRequests, codeQueueFull, "")
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
}

func TestClosedSchedulerIs503ShuttingDown(t *testing.T) {
	h := newHarness("")
	h.sched.submit = refuses(scheduler.ErrClosed)

	wantError(t, h.fetch(simpleFetch), http.StatusServiceUnavailable, codeShuttingDown, "")
}

func TestUnexpectedSubmitErrorIsInternal(t *testing.T) {
	h := newHarness("")
	h.sched.submit = refuses(errors.New("boom"))

	wantError(t, h.fetch(simpleFetch), http.StatusInternalServerError, codeInternal, "")
}

func TestShuttingDownResultIs503(t *testing.T) {
	h := newHarness("")
	h.sched.submit = returns(scheduler.FetchResult{State: scheduler.StateFailed, Err: executor.NewError(executor.ClassShuttingDown, "closing")})

	wantError(t, h.fetch(simpleFetch), http.StatusServiceUnavailable, codeShuttingDown, "")
}

func TestResultChannelClosedWithoutResultIsInternal(t *testing.T) {
	h := newHarness("")
	h.sched.submit = func(context.Context, executor.Task) (<-chan scheduler.FetchResult, error) {
		ch := make(chan scheduler.FetchResult)
		close(ch)
		return ch, nil
	}

	wantError(t, h.fetch(simpleFetch), http.StatusInternalServerError, codeInternal, "")
}

func TestPanicIsInternal(t *testing.T) {
	h := newHarness("")
	h.adm.build = func(admission.FetchRequest) (executor.Task, error) { panic("bug") }

	wantError(t, h.fetch(simpleFetch), http.StatusInternalServerError, codeInternal, "")
}

// serveCancelable runs one fetch through the handler with a context the test cancels once the
// task is queued, as when the client disconnects.
func serveCancelable(t *testing.T, h *harness, body string, queued <-chan struct{}) *writeTracker {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/fetch", strings.NewReader(body)).WithContext(ctx)
	w := newWriteTracker()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.srv.Handler().ServeHTTP(w, req)
	}()
	<-queued
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return after the client went away")
	}
	return w
}

func TestClientDisconnectWritesNothing(t *testing.T) {
	h := newHarness("")
	queued := make(chan struct{})
	h.sched.submit = blocksUntilCanceled(queued, nil, scheduler.FetchResult{})

	w := serveCancelable(t, h, simpleFetch, queued)

	if w.wrote {
		t.Errorf("handler wrote a response (%d %s) for a client that is gone", w.status, w.body.String())
	}
}

func TestClientDisconnectStoresNothing(t *testing.T) {
	h := newHarness("")
	queued := make(chan struct{})
	h.sched.submit = blocksUntilCanceled(queued, nil, scheduler.FetchResult{})

	w := serveCancelable(t, h, `{"url":"https://example.com/","mode":"stored"}`, queued)

	if w.wrote || h.store.putCount() != 0 {
		t.Errorf("wrote %v, puts %d; want nothing", w.wrote, h.store.putCount())
	}
}

func TestDoneResultAfterClientLeftStoresAndWritesNothing(t *testing.T) {
	h := newHarness("")
	queued := make(chan struct{})
	// A scheduler that finished the fetch just as the client left.
	h.sched.submit = func(ctx context.Context, t executor.Task) (<-chan scheduler.FetchResult, error) {
		ch := make(chan scheduler.FetchResult, 1)
		go func() {
			close(queued)
			<-ctx.Done()
			res := doneResult(textContent("late"))
			res.RequestID = t.RequestID
			ch <- res
		}()
		return ch, nil
	}

	w := serveCancelable(t, h, `{"url":"https://example.com/","mode":"stored"}`, queued)

	if w.wrote || h.store.putCount() != 0 {
		t.Errorf("wrote %v, puts %d; want nothing", w.wrote, h.store.putCount())
	}
}

func TestStoredResultIsWrittenToTheBlobStore(t *testing.T) {
	h := newHarness("")
	c := textContent("a,b\n")
	res := doneResult(c)
	res.Target = executor.TargetStatus{Class: executor.TargetOK, Code: 203}
	h.sched.submit = returns(res)

	rec := h.fetch(`{"url":"https://example.com/data.csv","mode":"stored"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d; body %s", rec.Code, rec.Body)
	}
	got := decodeMap(t, rec.Body.Bytes())
	if h.store.putCount() != 1 {
		t.Fatalf("puts = %d, want 1", h.store.putCount())
	}
	put := h.store.puts[0]
	wantLabels := map[string]string{"url": "https://example.com/data.csv", "final_url": res.FinalURL, "backend": "http", "target_code": "203"}
	if put.Key != got["request_id"] || put.Version != 1 || put.ContentType != c.Type || put.SHA256 != c.SHA256 ||
		!put.ExpiresAt.IsZero() || !reflect.DeepEqual(put.Labels, wantLabels) || string(h.store.putData[0]) != "a,b\n" {
		t.Errorf("put = %+v (data %q)", put, h.store.putData[0])
	}
	if !reflect.DeepEqual(got["blob"], map[string]any{"ref": "ref1", "url": "/v1/blobs/ref1"}) {
		t.Errorf("blob = %v", got["blob"])
	}
	if !reflect.DeepEqual(got["content"], map[string]any{"type": c.Type, "size": float64(c.Size), "sha256": c.SHA256}) {
		t.Errorf("content = %v, want metadata without encoding/data", got["content"])
	}
	if got["state"] != "done" || got["error"] != nil {
		t.Errorf("state/error = %v / %v", got["state"], got["error"])
	}
}

func TestAlreadyStoredIs409WithoutRetry(t *testing.T) {
	h := newHarness("")
	h.store.putErrs = []error{blob.ErrExists}

	rec := h.fetch(`{"url":"https://example.com/","mode":"stored"}`)

	wantError(t, rec, http.StatusConflict, codeAlreadyStored, "")
	if h.store.putCount() != 1 {
		t.Errorf("puts = %d, want 1", h.store.putCount())
	}
}

func TestStorageErrorIsRetriedOnce(t *testing.T) {
	h := newHarness("")
	h.store.putErrs = []error{errors.New("disk hiccup")}

	rec := h.fetch(`{"url":"https://example.com/","mode":"stored"}`)

	got := decodeMap(t, rec.Body.Bytes())
	if rec.Code != http.StatusOK || got["state"] != "done" || got["blob"] == nil {
		t.Errorf("status %d, body %s", rec.Code, rec.Body)
	}
	if h.store.putCount() != 2 {
		t.Errorf("puts = %d, want 2", h.store.putCount())
	}
}

func TestStorageErrorTwiceFailsTheRequest(t *testing.T) {
	h := newHarness("")
	h.store.putErrs = []error{errors.New("disk full"), errors.New("disk full")}

	rec := h.fetch(`{"url":"https://example.com/","mode":"stored"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d; body %s", rec.Code, rec.Body)
	}
	got := decodeMap(t, rec.Body.Bytes())
	if got["state"] != "failed" || got["content"] != nil || got["blob"] != nil || got["final_url"] != nil {
		t.Errorf("response = %v, want failed with null content and blob", got)
	}
	if e, _ := got["error"].(map[string]any); e == nil || e["class"] != "storage_error" {
		t.Errorf("error = %v, want class storage_error", got["error"])
	}
	if h.store.putCount() != 2 {
		t.Errorf("puts = %d, want 2", h.store.putCount())
	}
}
