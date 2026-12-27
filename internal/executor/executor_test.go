package executor

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/profile"
)

// fakeBackend calls fetch, or returns resp.
type fakeBackend struct {
	kind  BackendKind
	resp  Response
	err   error
	fetch func(ctx context.Context, req Request) (Response, error)
	calls atomic.Int32
	got   Request
}

func (b *fakeBackend) Kind() BackendKind { return b.kind }

func (b *fakeBackend) Fetch(ctx context.Context, req Request) (Response, error) {
	b.calls.Add(1)
	b.got = req
	if b.fetch != nil {
		return b.fetch(ctx, req)
	}
	return b.resp, b.err
}

// countLease counts Release calls; onRelease runs on each.
type countLease struct {
	n         atomic.Int32
	onRelease func()
}

func (l *countLease) Release() {
	l.n.Add(1)
	if l.onRelease != nil {
		l.onRelease()
	}
}

type mapIdentities map[string]ResolvedIdentity

func (m mapIdentities) Identity(name string) ResolvedIdentity { return m[name] }

func okResponse() Response {
	return Response{
		Target:      TargetStatus{Class: TargetOK, Code: 200},
		FinalURL:    "https://example.com/final",
		ContentType: "text/plain",
		Body:        []byte("hello"),
	}
}

func newTask(kind BackendKind) Task {
	return Task{
		RequestID: "req-1",
		Attempt:   2,
		URL:       "https://example.com/",
		Method:    "GET",
		Backend:   kind,
		Profile:   profile.BuiltinDefaults(),
	}
}

func run(t *testing.T, x *Executor, ctx context.Context, task Task, l Lease) AttemptResult {
	t.Helper()
	select {
	case r := <-x.Start(ctx, task, l):
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no result")
		return AttemptResult{}
	}
}

func singleBackend(b *fakeBackend) *Executor {
	return &Executor{Backends: map[BackendKind]Backend{b.kind: b}}
}

func TestResponseBecomesContentWithTargetFacts(t *testing.T) {
	resp := okResponse()
	resp.RetryAfter = 7 * time.Second
	b := &fakeBackend{kind: BackendHTTP, resp: resp}
	r := run(t, singleBackend(b), context.Background(), newTask(BackendHTTP), &countLease{})

	if r.Err != nil {
		t.Fatalf("Err = %v", r.Err)
	}
	if r.Content == nil || string(r.Content.Data) != "hello" || r.Content.Type != "text/plain; charset=utf-8" || !r.Content.Text {
		t.Fatalf("Content = %+v", r.Content)
	}
	if r.Target != resp.Target || r.FinalURL != resp.FinalURL || r.RetryAfter != 7*time.Second {
		t.Fatalf("result = %+v", r)
	}
}

func TestResultCarriesRequestIDAttemptBackendAndDuration(t *testing.T) {
	b := &fakeBackend{kind: BackendReader, fetch: func(context.Context, Request) (Response, error) {
		time.Sleep(5 * time.Millisecond)
		return okResponse(), nil
	}}
	r := run(t, singleBackend(b), context.Background(), newTask(BackendReader), &countLease{})
	if r.RequestID != "req-1" || r.Attempt != 2 || r.Backend != BackendReader {
		t.Fatalf("result = %+v", r)
	}
	if r.Duration < 5*time.Millisecond {
		t.Fatalf("Duration = %v", r.Duration)
	}
}

func TestTargetErrorIsAResponseNotAnError(t *testing.T) {
	resp := okResponse()
	resp.Target = TargetFromCode(503)
	b := &fakeBackend{kind: BackendHTTP, resp: resp}
	r := run(t, singleBackend(b), context.Background(), newTask(BackendHTTP), &countLease{})
	if r.Err != nil || r.Content == nil || r.Target.Code != 503 {
		t.Fatalf("result = %+v", r)
	}
}

func TestCanceledContextDoesNotCallBackend(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := &fakeBackend{kind: BackendHTTP, resp: okResponse()}
	r := run(t, singleBackend(b), ctx, newTask(BackendHTTP), &countLease{})
	if r.Err == nil || r.Err.Class != ClassCanceled || r.Content != nil {
		t.Fatalf("result = %+v", r)
	}
	if b.calls.Load() != 0 {
		t.Fatalf("backend called %d times", b.calls.Load())
	}
}

func TestCancelDuringFetchIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	b := &fakeBackend{kind: BackendHTTP, fetch: func(ctx context.Context, _ Request) (Response, error) {
		cancel()
		<-ctx.Done()
		return Response{}, NewError(ClassTargetUnreachable, "dial: context canceled")
	}}
	r := run(t, singleBackend(b), ctx, newTask(BackendHTTP), &countLease{})
	if r.Err == nil || r.Err.Class != ClassCanceled || r.Content != nil {
		t.Fatalf("result = %+v", r)
	}
}

func TestBackendErrorIsReportedAsIs(t *testing.T) {
	b := &fakeBackend{kind: BackendReader, err: NewError(ClassBackendUnavailable, "reader down")}
	r := run(t, singleBackend(b), context.Background(), newTask(BackendReader), &countLease{})
	if r.Err == nil || r.Err.Class != ClassBackendUnavailable || r.Err.Message != "reader down" {
		t.Fatalf("Err = %+v", r.Err)
	}
	if r.Content != nil || r.Target.Class != TargetUnknown {
		t.Fatalf("result = %+v", r)
	}
}

func TestNonExecutorErrorFromBackendIsInternal(t *testing.T) {
	b := &fakeBackend{kind: BackendHTTP, err: errors.New("boom")}
	r := run(t, singleBackend(b), context.Background(), newTask(BackendHTTP), &countLease{})
	if r.Err == nil || r.Err.Class != ClassInternal || r.Content != nil {
		t.Fatalf("result = %+v", r)
	}
}

func TestMissingBackendIsInternal(t *testing.T) {
	x := &Executor{}
	r := run(t, x, context.Background(), newTask(BackendReader), &countLease{})
	if r.Err == nil || r.Err.Class != ClassInternal {
		t.Fatalf("result = %+v", r)
	}
}

func TestBackendPanicIsInternal(t *testing.T) {
	b := &fakeBackend{kind: BackendHTTP, fetch: func(context.Context, Request) (Response, error) {
		panic("kaboom")
	}}
	r := run(t, singleBackend(b), context.Background(), newTask(BackendHTTP), &countLease{})
	if r.Err == nil || r.Err.Class != ClassInternal || r.Content != nil {
		t.Fatalf("result = %+v", r)
	}
	if r.RequestID != "req-1" || r.Attempt != 2 {
		t.Fatalf("result lost the task facts: %+v", r)
	}
}

func TestLeaseIsReleasedBeforeTranscoding(t *testing.T) {
	lease := &countLease{}
	var releasedAtTranscode int32 = -1
	orig := transcode
	transcode = func(ct string, body []byte) Content {
		releasedAtTranscode = lease.n.Load()
		return orig(ct, body)
	}
	t.Cleanup(func() { transcode = orig })

	b := &fakeBackend{kind: BackendHTTP, fetch: func(context.Context, Request) (Response, error) {
		if n := lease.n.Load(); n != 0 {
			t.Errorf("lease released %d times during Fetch", n)
		}
		return okResponse(), nil
	}}
	run(t, singleBackend(b), context.Background(), newTask(BackendHTTP), lease)
	if releasedAtTranscode != 1 {
		t.Fatalf("lease releases when transcoding started = %d, want 1", releasedAtTranscode)
	}
}

func TestTranscodingPanicIsInternal(t *testing.T) {
	orig := transcode
	transcode = func(string, []byte) Content { panic("bad transcoder") }
	t.Cleanup(func() { transcode = orig })

	lease := &countLease{}
	b := &fakeBackend{kind: BackendHTTP, resp: okResponse()}
	r := run(t, singleBackend(b), context.Background(), newTask(BackendHTTP), lease)
	if r.Err == nil || r.Err.Class != ClassInternal || r.Content != nil {
		t.Fatalf("result = %+v", r)
	}
	if lease.n.Load() != 1 {
		t.Fatalf("lease released %d times", lease.n.Load())
	}
}

func TestLeaseIsReleasedExactlyOnceOnEveryPath(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		b    *fakeBackend
	}{
		{"response", context.Background(), &fakeBackend{kind: BackendHTTP, resp: okResponse()}},
		{"backend error", context.Background(), &fakeBackend{kind: BackendHTTP, err: NewError(ClassTargetTimeout, "slow")}},
		{"panic", context.Background(), &fakeBackend{kind: BackendHTTP, fetch: func(context.Context, Request) (Response, error) { panic("x") }}},
		{"canceled before", canceledCtx, &fakeBackend{kind: BackendHTTP, resp: okResponse()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lease := &countLease{}
			run(t, singleBackend(tt.b), tt.ctx, newTask(BackendHTTP), lease)
			if n := lease.n.Load(); n != 1 {
				t.Fatalf("lease released %d times, want 1", n)
			}
		})
	}
}

func TestNilLeaseIsAllowed(t *testing.T) {
	b := &fakeBackend{kind: BackendHTTP, resp: okResponse()}
	r := run(t, singleBackend(b), context.Background(), newTask(BackendHTTP), nil)
	if r.Err != nil {
		t.Fatalf("Err = %v", r.Err)
	}
}

func TestResultIsSentEvenWhenNobodyReads(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	lease := &countLease{onRelease: wg.Done}
	b := &fakeBackend{kind: BackendHTTP, resp: okResponse()}
	ch := singleBackend(b).Start(context.Background(), newTask(BackendHTTP), lease)
	wg.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for len(ch) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("result never buffered")
		}
		time.Sleep(time.Millisecond)
	}
	if cap(ch) != 1 {
		t.Fatalf("cap = %d, want 1", cap(ch))
	}
}

func TestChannelDeliversExactlyOneResultThenCloses(t *testing.T) {
	b := &fakeBackend{kind: BackendHTTP, resp: okResponse()}
	ch := singleBackend(b).Start(context.Background(), newTask(BackendHTTP), &countLease{})
	if _, ok := <-ch; !ok {
		t.Fatal("channel closed without a result")
	}
	select {
	case r, ok := <-ch:
		if ok {
			t.Fatalf("second result %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("channel not closed after the result")
	}
}

func TestProfileWithoutIdentityGetsEmptyIdentity(t *testing.T) {
	b := &fakeBackend{kind: BackendHTTP, resp: okResponse()}
	run(t, singleBackend(b), context.Background(), newTask(BackendHTTP), &countLease{})
	if b.got.Identity.Name != "" || b.got.Identity.Cookies != nil || b.got.Identity.Headers != nil {
		t.Fatalf("Identity = %+v", b.got.Identity)
	}
}

func TestProfileIdentityIsLookedUp(t *testing.T) {
	id := ResolvedIdentity{Name: "mops", UserAgent: "UA", Cookies: []*http.Cookie{{Name: "a", Value: "1"}}}
	b := &fakeBackend{kind: BackendHTTP, resp: okResponse()}
	x := &Executor{Backends: map[BackendKind]Backend{BackendHTTP: b}, Identity: mapIdentities{"mops": id}}
	task := newTask(BackendHTTP)
	task.Profile.Identity = "mops"
	run(t, x, context.Background(), task, &countLease{})
	if b.got.Identity.Name != "mops" || b.got.Identity.UserAgent != "UA" || len(b.got.Identity.Cookies) != 1 {
		t.Fatalf("Identity = %+v", b.got.Identity)
	}
}

func TestHTTPBackendRequestCarriesTaskAndHTTPOptions(t *testing.T) {
	b := &fakeBackend{kind: BackendHTTP, resp: okResponse()}
	task := newTask(BackendHTTP)
	task.Method = "POST"
	task.Header = http.Header{"X-A": {"1"}}
	task.Body = []byte("payload")
	run(t, singleBackend(b), context.Background(), task, &countLease{})

	got := b.got
	if got.URL != task.URL || got.Method != "POST" || got.Header.Get("X-A") != "1" || string(got.Body) != "payload" {
		t.Fatalf("Request = %+v", got)
	}
	if got.HTTP != &task.Profile.HTTP || got.Reader != nil {
		t.Fatalf("options: HTTP=%p Reader=%p", got.HTTP, got.Reader)
	}
}

func TestBackendRequestCarriesTheTaskRequestID(t *testing.T) {
	b := &fakeBackend{kind: BackendReader, resp: okResponse()}
	task := newTask(BackendReader)
	run(t, singleBackend(b), context.Background(), task, &countLease{})
	if b.got.RequestID != task.RequestID || task.RequestID == "" {
		t.Fatalf("Request.RequestID = %q, want %q", b.got.RequestID, task.RequestID)
	}
}

func TestReaderBackendRequestCarriesReaderOptions(t *testing.T) {
	b := &fakeBackend{kind: BackendReader, resp: okResponse()}
	task := newTask(BackendReader)
	run(t, singleBackend(b), context.Background(), task, &countLease{})
	if b.got.Reader != &task.Profile.Reader || b.got.HTTP != nil {
		t.Fatalf("options: HTTP=%p Reader=%p", b.got.HTTP, b.got.Reader)
	}
}

func TestReaderMarkdownComesThroughAsText(t *testing.T) {
	resp := okResponse()
	resp.ContentType = "text/markdown; charset=utf-8"
	resp.Body = []byte("# Title")
	b := &fakeBackend{kind: BackendReader, resp: resp}
	r := run(t, singleBackend(b), context.Background(), newTask(BackendReader), &countLease{})
	if r.Content == nil || !r.Content.Text || r.Content.Type != "text/markdown; charset=utf-8" {
		t.Fatalf("Content = %+v", r.Content)
	}
}

func TestSessionExpiredOn401And403(t *testing.T) {
	for _, code := range []int{401, 403} {
		resp := okResponse()
		resp.Target = TargetFromCode(code)
		b := &fakeBackend{kind: BackendHTTP, resp: resp}
		r := run(t, singleBackend(b), context.Background(), newTask(BackendHTTP), &countLease{})
		if !r.SessionExpired {
			t.Errorf("code %d: SessionExpired = false", code)
		}
	}
}

func TestSessionExpiredWhenFinalURLMatchesLoginURL(t *testing.T) {
	resp := okResponse()
	resp.FinalURL = "https://example.com/login?next=/a"
	b := &fakeBackend{kind: BackendHTTP, resp: resp}
	task := newTask(BackendHTTP)
	task.Profile.Session.LoginURL = "https://example.com/login*"
	r := run(t, singleBackend(b), context.Background(), task, &countLease{})
	if !r.SessionExpired {
		t.Fatal("SessionExpired = false")
	}
}

func TestSessionNotExpiredOnOrdinaryResponse(t *testing.T) {
	b := &fakeBackend{kind: BackendHTTP, resp: okResponse()}
	task := newTask(BackendHTTP)
	task.Profile.Session.LoginURL = "https://example.com/login*"
	r := run(t, singleBackend(b), context.Background(), task, &countLease{})
	if r.SessionExpired {
		t.Fatal("SessionExpired = true")
	}
}
