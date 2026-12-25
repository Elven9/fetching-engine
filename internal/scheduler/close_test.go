package scheduler_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

func TestSubmitAfterCloseIsErrClosed(t *testing.T) {
	e := newEnv(t)
	if err := e.s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	_, err := e.s.Submit(context.Background(), task("a", "k", executor.CostHTTP, prof()))
	if !errors.Is(err, scheduler.ErrClosed) {
		t.Fatalf("err = %v, want ErrClosed", err)
	}
}

func TestCloseFailsQueuedAndDelayedTasks(t *testing.T) {
	e := newEnv(t)
	one := prof(pacing(1000, 1000, 1))
	e.submit(task("a", "k", executor.CostHTTP, one))
	a := e.nextIs("a")
	queued := e.submit(task("b", "k", executor.CostHTTP, one))
	delayed := e.submit(task("c", "x", executor.CostHTTP, prof()))
	e.nextIs("c").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()

	closed := make(chan error, 1)
	go func() { closed <- e.s.Close(context.Background()) }()
	wantFailed(t, recv(t, queued), executor.ClassShuttingDown)
	wantFailed(t, recv(t, delayed), executor.ClassShuttingDown)
	a.Finish(okRes())
	if err := <-closed; err != nil {
		t.Fatalf("Close: %v", err)
	}
	e.advance(time.Hour)
	e.noStart()
}

func TestCloseWaitsForRunningAttempts(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	a := e.nextIs("a")
	closed := make(chan error, 1)
	go func() { closed <- e.s.Close(context.Background()) }()
	waitClosing(t, e)
	select {
	case err := <-closed:
		t.Fatalf("Close returned %v with an attempt running", err)
	case <-time.After(20 * time.Millisecond):
	}
	a.Finish(okRes())
	if r := recv(t, ch); r.State != scheduler.StateDone {
		t.Fatalf("running attempt result = %+v, want done", r)
	}
	if err := <-closed; err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestCloseReturnsContextErrorWhenItEndsFirst(t *testing.T) {
	e := newEnv(t)
	e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.s.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close = %v, want context.Canceled", err)
	}
}
