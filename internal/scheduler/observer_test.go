package scheduler_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/scheduler"
	"github.com/Elven9/fetch-engine/internal/scheduler/schedtest"
)

func TestNilObserverAndLoggerAreAllowed(t *testing.T) {
	clk, st := schedtest.NewClock(), schedtest.NewStarter()
	s := scheduler.New(profile.BuiltinEngine(), st, clk, nil, nil)
	ch, err := s.Submit(context.Background(), task("a", "k", executor.CostHTTP, prof()))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	a, ok := st.Next(patience)
	if !ok {
		t.Fatal("no attempt started")
	}
	a.Finish(okRes())
	if r := recv(t, ch); r.State != scheduler.StateDone {
		t.Fatalf("result = %+v, want done", r)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestObserverSeesStartThenAttemptResult(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(okRes())
	recv(t, ch)
	e.wantEvents("started a#1 waited=0s", "finished a#1 ok code=200")
}

func TestObserverSeesRetriesWithReasonAndDelay(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof(retryOn("backend_unavailable", "502"))))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(2 * time.Second)
	e.nextIs("a").Finish(codeRes(502, 0))
	e.settle()
	e.advance(4 * time.Second)
	e.nextIs("a").Finish(okRes())
	recv(t, ch)
	e.wantEvents(
		"started a#1 waited=0s",
		"finished a#1 backend_unavailable code=0",
		"retried a#1 reason=backend_unavailable delay=2s",
		"started a#2 waited=0s",
		"finished a#2 ok code=502",
		"retried a#2 reason=502 delay=4s",
		"started a#3 waited=0s",
		"finished a#3 ok code=200",
	)
}

func TestObserverSeesPauseFromRetryAfter(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof(retryOn())))
	e.nextIs("a").Finish(codeRes(429, 5*time.Second))
	recv(t, ch)
	e.wantEvents("started a#1 waited=0s", "finished a#1 ok code=429", "paused a#1 profile=default d=5s")
}

func TestObserverSeesNoPauseThatDoesNotExtend(t *testing.T) {
	e := newEnv(t)
	p := prof(retryOn())
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	a, b := e.nextIs("a"), e.nextIs("b")
	a.Finish(codeRes(429, 5*time.Second))
	e.settle()
	b.Finish(codeRes(503, 3*time.Second))
	e.settle()
	n := 0
	for _, ev := range e.obs.Events() {
		if strings.HasPrefix(ev, "paused ") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("Paused calls = %d, want 1; events %v", n, e.obs.Events())
	}
}

func TestStartedWaitIsQueueTimeOfEachAttempt(t *testing.T) {
	e := newEnv(t)
	one := prof(pacing(1000, 1000, 1))
	cha := e.submit(task("a", "k", executor.CostHTTP, one))
	a := e.nextIs("a")
	chb := e.submit(task("b", "k", executor.CostHTTP, one))
	e.advance(time.Second)
	a.Finish(failRes(executor.ClassBackendUnavailable)) // releases first: b starts; retry due in 2s
	e.settle()
	b := e.nextIs("b")
	e.advance(2 * time.Second) // a is back in the queue, b holds the slot
	e.advance(time.Second)
	b.Finish(okRes()) // releases first: a starts
	e.settle()
	e.nextIs("a").Finish(okRes())
	ra, rb := recv(t, cha), recv(t, chb)
	e.wantEvents(
		"started a#1 waited=0s",
		"started b#1 waited=1s",
		"finished a#1 backend_unavailable code=0",
		"retried a#1 reason=backend_unavailable delay=2s",
		"started a#2 waited=1s",
		"finished b#1 ok code=200",
		"finished a#2 ok code=200",
	)
	if ra.Attempts != 2 || ra.QueueWait != time.Second {
		t.Fatalf("a: attempts %d queue wait %v, want 2, 1s (backoff excluded)", ra.Attempts, ra.QueueWait)
	}
	if rb.Attempts != 1 || rb.QueueWait != time.Second {
		t.Fatalf("b: attempts %d queue wait %v, want 1, 1s", rb.Attempts, rb.QueueWait)
	}
}

func TestResultOfFirstAttemptHasOneAttempt(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(failRes(executor.ClassTargetUnreachable))
	if r := recv(t, ch); r.Attempts != 1 || r.QueueWait != 0 {
		t.Fatalf("attempts %d queue wait %v, want 1, 0", r.Attempts, r.QueueWait)
	}
}

func TestTaskRemovedBeforeFirstStartHasNoAttempts(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a")
	ctx, cancel := context.WithCancel(context.Background())
	ch := e.submitCtx(ctx, task("b", "k", executor.CostHTTP, p))
	e.advance(500 * time.Millisecond)
	cancel()
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassCanceled)
	if r.Attempts != 0 || r.QueueWait != 0 {
		t.Fatalf("attempts %d queue wait %v, want 0, 0", r.Attempts, r.QueueWait)
	}
	e.wantEvents("started a#1 waited=0s")
}

func TestDelayedRetryRemovedKeepsItsAttempts(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch := e.submitCtx(ctx, task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	cancel()
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassCanceled)
	if r.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", r.Attempts)
	}
}

func TestShutDownQueuedTaskHasNoAttempts(t *testing.T) {
	e := newEnv(t)
	one := prof(pacing(1000, 1000, 1))
	e.submit(task("a", "k", executor.CostHTTP, one))
	a := e.nextIs("a")
	ch := e.submit(task("b", "k", executor.CostHTTP, one))
	closed := make(chan error, 1)
	go func() { closed <- e.s.Close(context.Background()) }()
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassShuttingDown)
	if r.Attempts != 0 || r.QueueWait != 0 {
		t.Fatalf("attempts %d queue wait %v, want 0, 0", r.Attempts, r.QueueWait)
	}
	a.Finish(okRes())
	if err := <-closed; err != nil {
		t.Fatalf("Close: %v", err)
	}
}
