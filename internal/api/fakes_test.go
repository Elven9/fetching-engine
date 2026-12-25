package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Elven9/fetch-engine/internal/admission"
	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

// fakeAdmission records requests and builds a trivial task, or returns err.
type fakeAdmission struct {
	mu    sync.Mutex
	reqs  []admission.FetchRequest
	err   error
	build func(admission.FetchRequest) (executor.Task, error) // optional override
}

func (f *fakeAdmission) Build(req admission.FetchRequest) (executor.Task, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if f.build != nil {
		return f.build(req)
	}
	if f.err != nil {
		return executor.Task{}, f.err
	}
	return executor.Task{RequestID: req.RequestID, Attempt: 1, URL: req.URL, Method: "GET", Backend: executor.BackendHTTP}, nil
}

func (f *fakeAdmission) last(t *testing.T) admission.FetchRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		t.Fatal("admission.Build was not called")
	}
	return f.reqs[len(f.reqs)-1]
}

// fakeScheduler delegates Submit to a function.
type fakeScheduler struct {
	mu     sync.Mutex
	tasks  []executor.Task
	submit func(ctx context.Context, t executor.Task) (<-chan scheduler.FetchResult, error)
}

func (f *fakeScheduler) Submit(ctx context.Context, t executor.Task) (<-chan scheduler.FetchResult, error) {
	f.mu.Lock()
	f.tasks = append(f.tasks, t)
	f.mu.Unlock()
	return f.submit(ctx, t)
}

func (f *fakeScheduler) Close(context.Context) error { return nil }

func (f *fakeScheduler) submitted() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.tasks)
}

// returns makes Submit deliver res at once, with the task's request ID.
func returns(res scheduler.FetchResult) func(context.Context, executor.Task) (<-chan scheduler.FetchResult, error) {
	return func(_ context.Context, t executor.Task) (<-chan scheduler.FetchResult, error) {
		ch := make(chan scheduler.FetchResult, 1)
		res.RequestID = t.RequestID
		ch <- res
		close(ch)
		return ch, nil
	}
}

// refuses makes Submit fail with err.
func refuses(err error) func(context.Context, executor.Task) (<-chan scheduler.FetchResult, error) {
	return func(context.Context, executor.Task) (<-chan scheduler.FetchResult, error) { return nil, err }
}

// blocksUntilCanceled behaves like a queued task: it closes started, and delivers
// failed/canceled when ctx ends (or res when release is closed first).
func blocksUntilCanceled(started chan<- struct{}, release <-chan struct{}, res scheduler.FetchResult) func(context.Context, executor.Task) (<-chan scheduler.FetchResult, error) {
	return func(ctx context.Context, t executor.Task) (<-chan scheduler.FetchResult, error) {
		ch := make(chan scheduler.FetchResult, 1)
		go func() {
			defer close(ch)
			close(started)
			select {
			case <-ctx.Done():
				ch <- scheduler.FetchResult{RequestID: t.RequestID, State: scheduler.StateFailed, Flags: []scheduler.Flag{},
					Backend: t.Backend, Target: executor.TargetStatus{Class: executor.TargetUnknown},
					Err: executor.NewError(executor.ClassCanceled, "context canceled")}
			case <-release:
				res.RequestID = t.RequestID
				ch <- res
			}
		}()
		return ch, nil
	}
}

func textContent(s string) *executor.Content {
	sum := sha256.Sum256([]byte(s))
	return &executor.Content{Type: "text/csv; charset=utf-8", Text: true, Size: int64(len(s)), SHA256: hex.EncodeToString(sum[:]), Data: []byte(s)}
}

func doneResult(c *executor.Content) scheduler.FetchResult {
	return scheduler.FetchResult{
		State:    scheduler.StateDone,
		Backend:  executor.BackendHTTP,
		Target:   executor.TargetStatus{Class: executor.TargetOK, Code: 200},
		FinalURL: "https://example.com/final.csv",
		Content:  c,
	}
}

type storedObject struct {
	data []byte
	meta blob.Meta
}

// fakeStore is an in-memory blob.Store. putErrs are returned by successive Put calls first.
type fakeStore struct {
	mu      sync.Mutex
	objects map[string]storedObject
	puts    []blob.PutRequest
	putData [][]byte
	putErrs []error
	getErr  error
}

func newFakeStore() *fakeStore { return &fakeStore{objects: map[string]storedObject{}} }

func (f *fakeStore) Put(_ context.Context, req blob.PutRequest) (string, error) {
	data, err := io.ReadAll(req.Data)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts = append(f.puts, req)
	f.putData = append(f.putData, data)
	if len(f.putErrs) > 0 {
		err := f.putErrs[0]
		f.putErrs = f.putErrs[1:]
		if err != nil {
			return "", err
		}
	}
	ref := fmt.Sprintf("ref%d", len(f.objects)+1)
	f.objects[ref] = storedObject{data: data, meta: blob.Meta{
		Key: req.Key, Version: req.Version, ContentType: req.ContentType, Size: int64(len(data)),
		SHA256: req.SHA256, Labels: req.Labels,
	}}
	return ref, nil
}

func (f *fakeStore) Get(_ context.Context, ref string) (io.ReadCloser, blob.Meta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, blob.Meta{}, f.getErr
	}
	o, ok := f.objects[ref]
	if !ok {
		return nil, blob.Meta{}, blob.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(o.data)), o.meta, nil
}

func (f *fakeStore) Metadata(_ context.Context, ref string) (blob.Meta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return blob.Meta{}, f.getErr
	}
	o, ok := f.objects[ref]
	if !ok {
		return blob.Meta{}, blob.ErrNotFound
	}
	return o.meta, nil
}

func (f *fakeStore) Delete(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, ref)
	return nil
}

func (f *fakeStore) putCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.puts)
}

type harness struct {
	srv   *Server
	adm   *fakeAdmission
	sched *fakeScheduler
	store *fakeStore
}

func newHarness(token string) *harness {
	h := &harness{adm: &fakeAdmission{}, store: newFakeStore()}
	h.sched = &fakeScheduler{submit: returns(doneResult(textContent("a,b\n1,2\n")))}
	h.srv = New(Config{Admission: h.adm, Scheduler: h.sched, Blobs: h.store, Token: token})
	return h
}

// do sends a request through the server's handler.
func (h *harness) do(method, path, body string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (h *harness) fetch(body string) *httptest.ResponseRecorder {
	return h.do(http.MethodPost, "/v1/fetch", body, nil)
}

func decodeMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("response is not a JSON object: %v: %s", err, b)
	}
	return m
}

// wantError checks status and the error body's code (and field when non-empty).
func wantError(t *testing.T, rec *httptest.ResponseRecorder, status int, code, field string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details *struct {
				Field string `json:"field"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not JSON: %v: %s", err, rec.Body)
	}
	if body.Error.Code != code {
		t.Errorf("error.code = %q, want %q", body.Error.Code, code)
	}
	if body.Error.Message == "" {
		t.Error("error.message is empty")
	}
	if field == "" {
		return
	}
	if body.Error.Details == nil || body.Error.Details.Field != field {
		t.Errorf("error.details = %+v, want field %q", body.Error.Details, field)
	}
}

// writeTracker is a ResponseWriter that records whether anything was written.
type writeTracker struct {
	header http.Header
	mu     sync.Mutex
	wrote  bool
	status int
	body   bytes.Buffer
}

func newWriteTracker() *writeTracker { return &writeTracker{header: http.Header{}} }

func (w *writeTracker) Header() http.Header { return w.header }

func (w *writeTracker) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wrote, w.status = true, code
}

func (w *writeTracker) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.wrote {
		w.wrote, w.status = true, http.StatusOK
	}
	return w.body.Write(b)
}
