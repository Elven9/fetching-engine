package scheduler_test

import (
	"context"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

func TestStrictOrderWithinKey(t *testing.T) {
	e := newEnv(t, readerPool(4, 1, 3, time.Hour))
	x1 := task("x1", "kx", executor.CostLight, prof())
	e.submit(x1)
	e.submit(task("x2", "kx", executor.CostLight, prof()))
	a := e.nextIs("x1")
	e.nextIs("x2")
	// 2 of 4 units used: the heavy head of k does not fit, the light task behind it would.
	e.submit(task("h", "k", executor.CostHeavy, prof()))
	e.submit(task("l", "k", executor.CostLight, prof()))
	e.noStart()
	a.Finish(okRes())
	e.nextIs("h")
	e.noStart()
}

func TestRoundRobinAcrossKeys(t *testing.T) {
	e := newEnv(t, func(c *profile.Engine) { c.Pools.HTTP.MaxInflight = 1 })
	for _, tk := range []executor.Task{
		task("a1", "a", executor.CostHTTP, prof()),
		task("a2", "a", executor.CostHTTP, prof()),
		task("a3", "a", executor.CostHTTP, prof()),
		task("b1", "b", executor.CostHTTP, prof()),
		task("b2", "b", executor.CostHTTP, prof()),
	} {
		e.submit(tk)
	}
	for _, id := range []string{"a1", "b1", "a2", "b2", "a3"} {
		e.nextIs(id).Finish(okRes())
	}
}

func TestBlockedKeyDoesNotBlockOtherKeys(t *testing.T) {
	e := newEnv(t)
	slow := prof(pacing(1, 1, 10))
	e.submit(task("a1", "a", executor.CostHTTP, slow))
	e.submit(task("a2", "a", executor.CostHTTP, slow))
	e.submit(task("b1", "b", executor.CostHTTP, prof()))
	e.nextIs("a1")
	e.nextIs("b1")
	e.noStart()
}

// starvationSetup fills 3 of 4 Reader units with light tasks while a heavy head waits.
func starvationSetup(t *testing.T) (*env, []func()) {
	e := newEnv(t, readerPool(4, 1, 3, 10*time.Second))
	e.submit(task("l1", "k1", executor.CostLight, prof()))
	e.submit(task("l2", "k2", executor.CostLight, prof()))
	l1, l2 := e.nextIs("l1"), e.nextIs("l2")
	e.submit(task("h", "kh", executor.CostHeavy, prof()))
	e.submit(task("l3", "k3", executor.CostLight, prof()))
	l3 := e.nextIs("l3")
	e.noStart()
	finish := func(a interface{ Finish(executor.AttemptResult) }) func() {
		return func() { a.Finish(okRes()) }
	}
	return e, []func(){finish(l1), finish(l2), finish(l3)}
}

func TestStarvationGuardStopsLightTasksUntilHeavyFits(t *testing.T) {
	e, finish := starvationSetup(t)
	e.advance(10 * time.Second)
	finish[0]() // 2 units used: a light task would fit, the heavy one does not
	e.submit(task("l4", "k4", executor.CostLight, prof()))
	e.noStart()
	finish[1]() // 1 unit used: the heavy one fits
	e.nextIs("h")
	e.noStart()
	finish[2]()
	e.nextIs("l4")
	n := 0
	for _, ev := range e.obs.Events() {
		if ev == "starvation guard" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("StarvationGuard calls = %d, want 1", n)
	}
}

func TestLightTasksStartBeforeStarvationAfter(t *testing.T) {
	e, finish := starvationSetup(t)
	e.advance(9 * time.Second)
	finish[0]()
	e.submit(task("l4", "k4", executor.CostLight, prof()))
	e.nextIs("l4")
}

func TestStarvationGuardDoesNotStopHTTPTasks(t *testing.T) {
	e, finish := starvationSetup(t)
	e.advance(10 * time.Second)
	finish[0]()
	e.submit(task("x", "kx", executor.CostHTTP, prof()))
	e.nextIs("x")
}

func TestQueuedTaskRemovedWhenContextEnds(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a")
	ctx, cancel := context.WithCancel(context.Background())
	ch := e.submitCtx(ctx, task("b", "k", executor.CostHTTP, p))
	cancel()
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassCanceled)
	wantFlags(t, r)
	e.advance(time.Hour)
	e.noStart()
}

func TestRemovedTaskNeverTakesToken(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a")
	ctx, cancel := context.WithCancel(context.Background())
	ch := e.submitCtx(ctx, task("b", "k", executor.CostHTTP, p))
	e.submit(task("c", "k", executor.CostHTTP, p))
	cancel()
	recv(t, ch)
	e.advance(time.Second)
	e.nextIs("c")
}

func TestDelayedRetryRemovedWhenContextEnds(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch := e.submitCtx(ctx, task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	cancel()
	wantFailed(t, recv(t, ch), executor.ClassCanceled)
	e.advance(time.Hour)
	e.noStart()
	if n := e.local().Gauges().QueueTotal; n != 0 {
		t.Fatalf("QueueTotal = %d, want 0", n)
	}
}

func TestSubmitWithEndedContextFailsCanceled(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch := e.submitCtx(ctx, task("a", "k", executor.CostHTTP, prof()))
	wantFailed(t, recv(t, ch), executor.ClassCanceled)
	e.noStart()
}

func TestQueueFullPerKey(t *testing.T) {
	e := newEnv(t, func(c *profile.Engine) { c.Queue.MaxPerKey = 2 })
	p := prof(pacing(1, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.submit(task("c", "k", executor.CostHTTP, p))
	_, err := e.s.Submit(context.Background(), task("d", "k", executor.CostHTTP, p))
	queueFull(t, err)
	e.submit(task("x", "other", executor.CostHTTP, p))
}

func TestQueueFullTotal(t *testing.T) {
	e := newEnv(t, func(c *profile.Engine) {
		c.Queue.MaxTotal = 2
		c.Pools.HTTP.MaxInflight = 1
	})
	e.submit(task("a", "ka", executor.CostHTTP, prof()))
	e.submit(task("b", "kb", executor.CostHTTP, prof()))
	e.submit(task("c", "kc", executor.CostHTTP, prof()))
	_, err := e.s.Submit(context.Background(), task("d", "kd", executor.CostHTTP, prof()))
	queueFull(t, err)
}

func TestQueueFullRetryAfterIsTimeToNextToken(t *testing.T) {
	e := newEnv(t, func(c *profile.Engine) { c.Queue.MaxPerKey = 1 })
	p := prof(pacing(0.25, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	_, err := e.s.Submit(context.Background(), task("c", "k", executor.CostHTTP, p))
	if ra := queueFull(t, err).RetryAfter; ra != 4*time.Second {
		t.Fatalf("RetryAfter = %v, want 4s", ra)
	}
}

func TestQueueFullRetryAfterIsAtLeastOneSecond(t *testing.T) {
	e := newEnv(t, func(c *profile.Engine) { c.Queue.MaxPerKey = 1 })
	p := prof(pacing(1000, 1000, 1))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	_, err := e.s.Submit(context.Background(), task("c", "k", executor.CostHTTP, p))
	if ra := queueFull(t, err).RetryAfter; ra != time.Second {
		t.Fatalf("RetryAfter = %v, want 1s", ra)
	}
}

func TestDelayedRetryCountsTowardQueueBounds(t *testing.T) {
	e := newEnv(t, func(c *profile.Engine) { c.Queue.MaxPerKey = 1 })
	e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	_, err := e.s.Submit(context.Background(), task("b", "k", executor.CostHTTP, prof()))
	queueFull(t, err)
}

func TestRetryIsNeverRefusedByQueueBounds(t *testing.T) {
	e := newEnv(t, func(c *profile.Engine) { c.Queue.MaxPerKey = 1 })
	e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.submit(task("b", "k", executor.CostHTTP, prof()))
	a, b := e.nextIs("a"), e.nextIs("b")
	a.Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	b.Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(2 * time.Second)
	for _, id := range []string{"a", "b"} {
		if r := e.nextIs(id); r.Task.Attempt != 2 {
			t.Fatalf("attempt = %d, want 2", r.Task.Attempt)
		}
	}
}

func TestResultChannelGetsOneResultThenCloses(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(okRes())
	recv(t, ch)
	select {
	case _, open := <-ch:
		if open {
			t.Fatal("second value on the result channel")
		}
	case <-time.After(patience):
		t.Fatal("result channel not closed")
	}
}

func TestDeliveryDoesNotBlockWhenCallerIsGone(t *testing.T) {
	e := newEnv(t)
	_ = e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(okRes())
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	if err := e.s.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestDoneResultFromResponse(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(okRes())
	r := recv(t, ch)
	if r.State != scheduler.StateDone || r.Content == nil || r.FinalURL == "" || r.Err != nil {
		t.Fatalf("result = %+v, want done with content and URL", r)
	}
	if r.RequestID != "a" || r.Backend != executor.BackendHTTP {
		t.Fatalf("result = %+v, want request a on http", r)
	}
	wantFlags(t, r)
}

func TestTargetErrorIsDoneWithFlag(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(codeRes(404, 0))
	r := recv(t, ch)
	if r.State != scheduler.StateDone || r.Target.Code != 404 {
		t.Fatalf("result = %+v, want done 404", r)
	}
	wantFlags(t, r, scheduler.FlagTargetError)
}

func TestFailedResultHasNoContentOrFinalURL(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	res := failRes(executor.ClassTargetUnreachable)
	res.FinalURL = "https://example.com/somewhere"
	e.nextIs("a").Finish(res)
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassTargetUnreachable)
	if r.Content != nil || r.FinalURL != "" {
		t.Fatalf("result = %+v, want no content and no URL", r)
	}
}

func TestFlagsAreOrderedOnDoneResult(t *testing.T) {
	e := newEnv(t)
	p := prof(retryOn("503"), func(p *profile.Profile) { p.Retry.MaxAttempts = 1 })
	ch := e.submit(task("a", "k", executor.CostHTTP, p))
	res := codeRes(503, 0)
	res.SessionExpired = true
	e.nextIs("a").Finish(res)
	wantFlags(t, recv(t, ch), scheduler.FlagTargetError, scheduler.FlagSessionExpired, scheduler.FlagRetriesExhausted)
}

func TestFlagsAreOrderedOnFailedResult(t *testing.T) {
	e := newEnv(t)
	p := prof(func(p *profile.Profile) { p.Retry.MaxAttempts = 1 })
	ch := e.submit(task("a", "k", executor.CostHTTP, p))
	res := failRes(executor.ClassBackendUnavailable)
	res.SessionExpired = true
	e.nextIs("a").Finish(res)
	wantFlags(t, recv(t, ch), scheduler.FlagSessionExpired, scheduler.FlagBackendUnavailable, scheduler.FlagRetriesExhausted)
}
