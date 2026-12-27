package scheduler_test

import (
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

func named(name string) func(*profile.Profile) {
	return func(p *profile.Profile) { p.Name = name }
}

func TestGaugesReportQueuesPoolsAndInflight(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1, 1, 10), named("slow"))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.submit(task("r", "kr", executor.CostHeavy, prof()))
	e.next()
	e.next()
	g := e.local().Gauges()
	if len(g.Queued) != 1 || g.Queued["slow"] != 1 || len(g.Delayed) != 0 || g.QueueTotal != 1 {
		t.Fatalf("queued = %v delayed %v total %d, want slow:1, none, total 1", g.Queued, g.Delayed, g.QueueTotal)
	}
	if g.QueueMaxTotal != 10000 {
		t.Fatalf("QueueMaxTotal = %d, want 10000", g.QueueMaxTotal)
	}
	if g.Pools["http"] != (scheduler.PoolUse{Used: 1, Capacity: 32}) || g.Pools["reader"] != (scheduler.PoolUse{Used: 3, Capacity: 8}) {
		t.Fatalf("pools = %v", g.Pools)
	}
	if len(g.Inflight) != 2 || g.Inflight[executor.CostHTTP] != 1 || g.Inflight[executor.CostHeavy] != 1 {
		t.Fatalf("inflight = %v", g.Inflight)
	}
}

func TestGaugesReportDelayedRetriesPerProfile(t *testing.T) {
	e := newEnv(t)
	e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	g := e.local().Gauges()
	if len(g.Delayed) != 1 || g.Delayed["default"] != 1 || len(g.Queued) != 0 || g.QueueTotal != 1 {
		t.Fatalf("delayed = %v queued %v total %d, want default:1, none, total 1", g.Delayed, g.Queued, g.QueueTotal)
	}
	if len(g.Inflight) != 0 {
		t.Fatalf("inflight = %v, want none", g.Inflight)
	}
}

func TestGaugesCountKeysPausedNow(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof(retryOn())))
	e.nextIs("a").Finish(codeRes(429, 5*time.Second))
	recv(t, ch)
	if n := e.local().Gauges().PausedKeys; n != 1 {
		t.Fatalf("PausedKeys = %d, want 1", n)
	}
	e.advance(5 * time.Second)
	if n := e.local().Gauges().PausedKeys; n != 0 {
		t.Fatalf("PausedKeys after the pause = %d, want 0", n)
	}
}
