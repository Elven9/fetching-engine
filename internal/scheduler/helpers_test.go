package scheduler_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/scheduler"
	"github.com/Elven9/fetch-engine/internal/scheduler/schedtest"
)

// patience bounds every real-time wait in the tests; the Scheduler itself uses only the fake
// clock.
const patience = 2 * time.Second

type env struct {
	t   *testing.T
	clk *schedtest.Clock
	st  *schedtest.Starter
	obs *recObserver
	buf *syncBuffer // the Scheduler's log, JSON lines
	s   scheduler.Scheduler
}

// newEnv returns a Scheduler with a recording Observer and a logger at info level.
func newEnv(t *testing.T, mods ...func(*profile.Engine)) *env {
	t.Helper()
	return newEnvLevel(t, slog.LevelInfo, mods...)
}

// newEnvLevel is newEnv with a logger at level.
func newEnvLevel(t *testing.T, level slog.Level, mods ...func(*profile.Engine)) *env {
	t.Helper()
	eng := profile.BuiltinEngine()
	for _, m := range mods {
		m(&eng)
	}
	clk, st := schedtest.NewClock(), schedtest.NewStarter()
	obs, buf := &recObserver{}, &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: level}))
	e := &env{t: t, clk: clk, st: st, obs: obs, buf: buf, s: scheduler.New(eng, st, clk, obs, log)}
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = e.s.Close(ctx)
	})
	return e
}

func (e *env) local() *scheduler.Local { return e.s.(*scheduler.Local) }

// recObserver is a scheduler.Observer that records every call as a line of text.
type recObserver struct {
	mu     sync.Mutex
	events []string
}

func (o *recObserver) add(format string, args ...any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, fmt.Sprintf(format, args...))
}

func (o *recObserver) Started(t executor.Task, waited time.Duration) {
	o.add("started %s#%d waited=%v", t.RequestID, t.Attempt, waited)
}

func (o *recObserver) AttemptFinished(t executor.Task, r executor.AttemptResult) {
	outcome := "ok"
	if r.Err != nil {
		outcome = string(r.Err.Class)
	}
	o.add("finished %s#%d %s code=%d", t.RequestID, t.Attempt, outcome, r.Target.Code)
}

func (o *recObserver) Retried(t executor.Task, reason string, delay time.Duration) {
	o.add("retried %s#%d reason=%s delay=%v", t.RequestID, t.Attempt, reason, delay)
}

func (o *recObserver) Paused(t executor.Task, d time.Duration) {
	o.add("paused %s#%d profile=%s d=%v", t.RequestID, t.Attempt, t.Profile.Name, d)
}

func (o *recObserver) StarvationGuard() { o.add("starvation guard") }

// Events returns the calls recorded so far, in order.
func (o *recObserver) Events() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.events)
}

// wantEvents checks the observer calls recorded so far.
func (e *env) wantEvents(want ...string) {
	e.t.Helper()
	if got := e.obs.Events(); !slices.Equal(got, want) {
		e.t.Fatalf("observer calls:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// logs returns the Scheduler's log lines with message msg, decoded.
func (e *env) logs(msg string) []map[string]any {
	e.t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(e.buf.String()))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			e.t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		if m["msg"] == msg {
			out = append(out, m)
		}
	}
	return out
}

// prof is the built-in default profile with pacing out of the way and a known retry policy.
func prof(mods ...func(*profile.Profile)) *profile.Profile {
	p := profile.BuiltinDefaults()
	p.Pacing = profile.Pacing{Rate: 1000, Burst: 1000, MaxInflight: 1000}
	p.Retry = profile.Retry{
		MaxAttempts: 3,
		Backoff:     profile.BackoffExponential,
		Base:        2 * time.Second,
		Max:         2 * time.Minute,
		On:          []string{"backend_unavailable"},
	}
	for _, m := range mods {
		m(p)
	}
	return p
}

func pacing(rate float64, burst, inflight int) func(*profile.Profile) {
	return func(p *profile.Profile) { p.Pacing = profile.Pacing{Rate: rate, Burst: burst, MaxInflight: inflight} }
}

func retryOn(on ...string) func(*profile.Profile) {
	return func(p *profile.Profile) { p.Retry.On = on }
}

func task(id, key string, cost executor.CostClass, p *profile.Profile) executor.Task {
	b := executor.BackendReader
	if cost == executor.CostHTTP {
		b = executor.BackendHTTP
	}
	return executor.Task{
		RequestID: id, Attempt: 1, URL: "https://" + key + "/" + id, Method: "GET",
		Backend: b, Cost: cost, PacingKey: key, Profile: p,
	}
}

func (e *env) submit(t executor.Task) <-chan scheduler.FetchResult {
	e.t.Helper()
	return e.submitCtx(context.Background(), t)
}

func (e *env) submitCtx(ctx context.Context, t executor.Task) <-chan scheduler.FetchResult {
	e.t.Helper()
	ch, err := e.s.Submit(ctx, t)
	if err != nil {
		e.t.Fatalf("Submit(%s): %v", t.RequestID, err)
	}
	return ch
}

// settle waits until the Scheduler has handled every timer fire and attempt result so far.
func (e *env) settle() {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for scheduler.Processed(e.s) < e.clk.Fired()+e.st.Delivered() {
		if time.Now().After(deadline) {
			e.t.Fatal("scheduler did not settle")
		}
		time.Sleep(time.Millisecond)
	}
}

func (e *env) advance(d time.Duration) {
	e.t.Helper()
	e.clk.Advance(d)
	e.settle()
}

// next returns the next started attempt.
func (e *env) next() *schedtest.Attempt {
	e.t.Helper()
	a, ok := e.st.Next(patience)
	if !ok {
		e.t.Fatal("no attempt started")
	}
	return a
}

// nextIs returns the next started attempt and checks its request ID.
func (e *env) nextIs(id string) *schedtest.Attempt {
	e.t.Helper()
	a := e.next()
	if a.Task.RequestID != id {
		e.t.Fatalf("started %s, want %s", a.Task.RequestID, id)
	}
	return a
}

// noStart checks that nothing else has started once the Scheduler settled.
func (e *env) noStart() {
	e.t.Helper()
	e.settle()
	if e.st.Pending() > 0 {
		a, _ := e.st.Next(0)
		e.t.Fatalf("unexpected start of %s (attempt %d)", a.Task.RequestID, a.Task.Attempt)
	}
}

func recv(t *testing.T, ch <-chan scheduler.FetchResult) scheduler.FetchResult {
	t.Helper()
	select {
	case r, ok := <-ch:
		if !ok {
			t.Fatal("result channel closed without a result")
		}
		return r
	case <-time.After(patience):
		t.Fatal("no result")
	}
	return scheduler.FetchResult{}
}

func okRes() executor.AttemptResult {
	return codeRes(200, 0)
}

func codeRes(code int, retryAfter time.Duration) executor.AttemptResult {
	return executor.AttemptResult{
		Target:     executor.TargetFromCode(code),
		FinalURL:   "https://example.com/final",
		Content:    &executor.Content{Type: "text/plain; charset=utf-8", Text: true, Size: 2, Data: []byte("hi")},
		RetryAfter: retryAfter,
	}
}

func failRes(c executor.Class) executor.AttemptResult {
	return executor.AttemptResult{
		Target: executor.TargetStatus{Class: executor.TargetUnknown},
		Err:    executor.NewError(c, "test"),
	}
}

func wantFailed(t *testing.T, r scheduler.FetchResult, c executor.Class) {
	t.Helper()
	if r.State != scheduler.StateFailed || r.Err == nil || r.Err.Class != c {
		t.Fatalf("result = %+v, want failed %s", r, c)
	}
}

func wantFlags(t *testing.T, r scheduler.FetchResult, want ...scheduler.Flag) {
	t.Helper()
	if !slices.Equal(r.Flags, want) {
		t.Fatalf("flags = %v, want %v", r.Flags, want)
	}
}

func queueFull(t *testing.T, err error) *scheduler.QueueFullError {
	t.Helper()
	var qf *scheduler.QueueFullError
	if !errors.Is(err, scheduler.ErrQueueFull) || !errors.As(err, &qf) {
		t.Fatalf("err = %v, want ErrQueueFull", err)
	}
	return qf
}
