package scheduler_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

func TestCanceledAttemptIsFinalWithoutRetry(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof(retryOn("canceled"))))
	e.nextIs("a").Finish(failRes(executor.ClassCanceled))
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassCanceled)
	wantFlags(t, r)
	e.advance(time.Hour)
	e.noStart()
}

func TestAttemptEndingAfterContextDoneIsFinal(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch := e.submitCtx(ctx, task("a", "k", executor.CostHTTP, prof()))
	a := e.nextIs("a")
	cancel()
	a.Finish(failRes(executor.ClassBackendUnavailable))
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassBackendUnavailable)
	wantFlags(t, r, scheduler.FlagBackendUnavailable)
	e.advance(time.Hour)
	e.noStart()
}

func TestAttemptEndingDuringCloseIsFinal(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	a := e.nextIs("a")
	closed := make(chan error, 1)
	go func() { closed <- e.s.Close(context.Background()) }()
	waitClosing(t, e)
	a.Finish(failRes(executor.ClassBackendUnavailable))
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassBackendUnavailable)
	wantFlags(t, r, scheduler.FlagBackendUnavailable)
	if err := <-closed; err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// waitClosing waits until Close has started, seen as Submit returning ErrClosed. The probe has
// an ended context, so before Close it fails at once without being queued.
func waitClosing(t *testing.T, e *env) {
	t.Helper()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	deadline := time.Now().Add(patience)
	for {
		_, err := e.s.Submit(ended, task("probe", "probe", executor.CostHTTP, prof()))
		if errors.Is(err, scheduler.ErrClosed) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("scheduler never started closing")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRetryOnErrorClass(t *testing.T) {
	e := newEnv(t)
	e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(2 * time.Second)
	if a := e.nextIs("a"); a.Task.Attempt != 2 {
		t.Fatalf("attempt = %d, want 2", a.Task.Attempt)
	}
}

func TestRetryOnTargetCode(t *testing.T) {
	e := newEnv(t)
	e.submit(task("a", "k", executor.CostHTTP, prof(retryOn("502"))))
	e.nextIs("a").Finish(codeRes(502, 0))
	e.settle()
	e.advance(2 * time.Second)
	if a := e.nextIs("a"); a.Task.Attempt != 2 {
		t.Fatalf("attempt = %d, want 2", a.Task.Attempt)
	}
}

func TestNotRetryableAttemptIsFinal(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof(retryOn("backend_unavailable", "503"))))
	e.nextIs("a").Finish(failRes(executor.ClassTargetTimeout))
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassTargetTimeout)
	wantFlags(t, r)
	e.advance(time.Hour)
	e.noStart()
}

func TestPauseOn429WithRetryAfter(t *testing.T) {
	e := newEnv(t)
	p := prof(retryOn())
	ch := e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(codeRes(429, 5*time.Second))
	recv(t, ch)
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.noStart()
	e.advance(4999 * time.Millisecond)
	e.noStart()
	e.advance(time.Millisecond)
	e.nextIs("b")
}

func TestPauseOn503WithRetryAfter(t *testing.T) {
	e := newEnv(t)
	p := prof(retryOn())
	ch := e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(codeRes(503, 5*time.Second))
	recv(t, ch)
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.advance(4999 * time.Millisecond)
	e.noStart()
	e.advance(time.Millisecond)
	e.nextIs("b")
}

func TestPauseAppliesWhenTaskRetries(t *testing.T) {
	e := newEnv(t)
	p := prof(retryOn("429"))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(codeRes(429, 5*time.Second))
	e.settle()
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.advance(4999 * time.Millisecond)
	e.noStart()
	e.advance(time.Millisecond)
	e.nextIs("b")
	if a := e.nextIs("a"); a.Task.Attempt != 2 {
		t.Fatalf("attempt = %d, want 2", a.Task.Attempt)
	}
}

func TestPauseIsCappedAtRetryMax(t *testing.T) {
	e := newEnv(t)
	p := prof(retryOn(), func(p *profile.Profile) { p.Retry.Max = 3 * time.Second })
	ch := e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(codeRes(429, 10*time.Second))
	recv(t, ch)
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.advance(2999 * time.Millisecond)
	e.noStart()
	e.advance(time.Millisecond)
	e.nextIs("b")
}

func TestNoPauseOnOtherCodes(t *testing.T) {
	e := newEnv(t)
	p := prof(retryOn())
	ch := e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(codeRes(500, 5*time.Second))
	recv(t, ch)
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.nextIs("b")
}

func TestPauseDoesNotAffectOtherKeys(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof(retryOn())))
	e.nextIs("a").Finish(codeRes(429, 5*time.Second))
	recv(t, ch)
	e.submit(task("b", "other", executor.CostHTTP, prof()))
	e.nextIs("b")
}

func TestAttemptsSpentGiveRetriesExhausted(t *testing.T) {
	e := newEnv(t)
	p := prof(func(p *profile.Profile) { p.Retry.MaxAttempts = 2 })
	ch := e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(2 * time.Second)
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	r := recv(t, ch)
	wantFailed(t, r, executor.ClassBackendUnavailable)
	wantFlags(t, r, scheduler.FlagBackendUnavailable, scheduler.FlagRetriesExhausted)
	e.advance(time.Hour)
	e.noStart()
}

func TestRetryAfterBeyondRetryMaxGivesRetriesExhausted(t *testing.T) {
	e := newEnv(t)
	p := prof(retryOn("503"), func(p *profile.Profile) { p.Retry.Max = 3 * time.Second })
	ch := e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(codeRes(503, 10*time.Second))
	r := recv(t, ch)
	if r.State != scheduler.StateDone {
		t.Fatalf("state = %s, want done", r.State)
	}
	wantFlags(t, r, scheduler.FlagTargetError, scheduler.FlagRetriesExhausted)
	e.advance(time.Hour)
	e.noStart()
}

func TestExponentialBackoffDoublesDelay(t *testing.T) {
	e := newEnv(t)
	p := prof(func(p *profile.Profile) { p.Retry.Base = time.Second })
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(999 * time.Millisecond)
	e.noStart()
	e.advance(time.Millisecond)
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(1999 * time.Millisecond)
	e.noStart()
	e.advance(time.Millisecond)
	if a := e.nextIs("a"); a.Task.Attempt != 3 {
		t.Fatalf("attempt = %d, want 3", a.Task.Attempt)
	}
}

func TestConstantBackoffKeepsDelay(t *testing.T) {
	e := newEnv(t)
	p := prof(func(p *profile.Profile) {
		p.Retry.Backoff = profile.BackoffConstant
		p.Retry.Base = 3 * time.Second
	})
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(3 * time.Second)
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(2999 * time.Millisecond)
	e.noStart()
	e.advance(time.Millisecond)
	e.nextIs("a")
}

func TestRetryDelayIsAtLeastRetryAfter(t *testing.T) {
	e := newEnv(t)
	p := prof(retryOn("500"), func(p *profile.Profile) { p.Retry.Base = time.Second })
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(codeRes(500, 5*time.Second))
	e.settle()
	e.advance(4999 * time.Millisecond)
	e.noStart()
	e.advance(time.Millisecond)
	e.nextIs("a")
}

func TestRetryGoesToTailOfKeyQueue(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1000, 1000, 1), func(p *profile.Profile) { p.Retry.Base = time.Second })
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.submit(task("c", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	b := e.nextIs("b")
	e.settle()
	e.advance(time.Second)
	b.Finish(okRes())
	e.nextIs("c").Finish(okRes())
	if a := e.nextIs("a"); a.Task.Attempt != 2 {
		t.Fatalf("attempt = %d, want 2", a.Task.Attempt)
	}
}

func TestRetryNeedsNewToken(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1, 1, 10), func(p *profile.Profile) { p.Retry.Base = 100 * time.Millisecond })
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(100 * time.Millisecond)
	e.noStart()
	e.advance(900 * time.Millisecond)
	e.nextIs("a")
}

func TestFinalResultIsFromLastAttempt(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(2 * time.Second)
	e.nextIs("a").Finish(codeRes(404, 0))
	r := recv(t, ch)
	if r.State != scheduler.StateDone || r.Target.Code != 404 || r.Err != nil {
		t.Fatalf("result = %+v, want done 404 from the second attempt", r)
	}
	wantFlags(t, r, scheduler.FlagTargetError)
}
