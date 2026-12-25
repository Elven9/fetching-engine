package scheduler_test

import (
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

func TestTaskStartsWhenAllLimitsHold(t *testing.T) {
	e := newEnv(t)
	e.submit(task("a", "k", executor.CostHTTP, prof()))
	a := e.nextIs("a")
	if a.Lease == nil {
		t.Fatal("attempt started without a lease")
	}
}

func TestTokenIsConsumedAtStartAndNotReturned(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a").Finish(okRes())
	e.settle()
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.noStart()
	e.advance(time.Second)
	e.nextIs("b")
}

func TestTokenRefillStartsWaitingTask(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(2, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.nextIs("a")
	e.noStart()
	e.advance(499 * time.Millisecond)
	e.noStart()
	e.advance(time.Millisecond)
	e.nextIs("b")
}

func TestBurstAllowsThatManyImmediateStarts(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1, 3, 10))
	for _, id := range []string{"a", "b", "c", "d"} {
		e.submit(task(id, "k", executor.CostHTTP, p))
	}
	e.nextIs("a")
	e.nextIs("b")
	e.nextIs("c")
	e.noStart()
}

func TestInflightCapPerKey(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1000, 1000, 1))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	a := e.nextIs("a")
	e.noStart()
	a.Finish(okRes())
	e.nextIs("b")
}

func TestHTTPPoolCapacity(t *testing.T) {
	e := newEnv(t, func(c *profile.Engine) { c.Pools.HTTP.MaxInflight = 2 })
	e.submit(task("a", "ka", executor.CostHTTP, prof()))
	e.submit(task("b", "kb", executor.CostHTTP, prof()))
	e.submit(task("c", "kc", executor.CostHTTP, prof()))
	a := e.nextIs("a")
	e.nextIs("b")
	e.noStart()
	a.Finish(okRes())
	e.nextIs("c")
}

func readerPool(capacity, light, heavy int, starve time.Duration) func(*profile.Engine) {
	return func(c *profile.Engine) {
		c.Pools.Reader = profile.ReaderPool{
			Capacity: capacity, Weights: profile.Weights{Light: light, Heavy: heavy}, StarvationAfter: starve,
		}
	}
}

func TestReaderPoolCountsWeights(t *testing.T) {
	e := newEnv(t, readerPool(4, 1, 3, 10*time.Second))
	e.submit(task("h", "kh", executor.CostHeavy, prof()))
	e.submit(task("l1", "k1", executor.CostLight, prof()))
	e.submit(task("l2", "k2", executor.CostLight, prof()))
	e.nextIs("h")
	l1 := e.nextIs("l1")
	e.noStart()
	l1.Finish(okRes())
	e.nextIs("l2")
}

func TestPoolsAreSeparatePerCostClass(t *testing.T) {
	e := newEnv(t, readerPool(1, 1, 1, 10*time.Second), func(c *profile.Engine) { c.Pools.HTTP.MaxInflight = 1 })
	e.submit(task("r", "kr", executor.CostLight, prof()))
	e.submit(task("h", "kh", executor.CostHTTP, prof()))
	e.nextIs("r")
	e.nextIs("h")
}

func TestHeavyTaskHeavierThanPoolStillStarts(t *testing.T) {
	e := newEnv(t, readerPool(2, 1, 3, 10*time.Second))
	e.submit(task("h", "kh", executor.CostHeavy, prof()))
	e.nextIs("h")
}

func TestLeaseReleaseIsIdempotent(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1000, 1000, 1))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.submit(task("c", "k", executor.CostHTTP, p))
	a := e.nextIs("a")
	a.Lease.Release()
	a.Lease.Release()
	e.nextIs("b")
	e.noStart()
}

func TestLeaseReleasedOnResultWhenExecutorDidNot(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1000, 1000, 1))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.nextIs("a").Send(okRes())
	e.settle()
	e.nextIs("b")
}
