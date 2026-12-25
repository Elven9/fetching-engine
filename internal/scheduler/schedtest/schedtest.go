// Package schedtest provides a fake Clock and a fake Starter for testing code built on package
// scheduler.
package schedtest

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

// Clock is a fake scheduler.Clock. Time moves only through Advance.
type Clock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*Timer
	fired  atomic.Int64
}

// NewClock returns a Clock set to 2026-12-25 00:00 UTC.
func NewClock() *Clock {
	return &Clock{now: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)}
}

// Now returns the fake time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// NewTimer returns a timer that fires on the first Advance reaching now+d.
func (c *Clock) NewTimer(d time.Duration) scheduler.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &Timer{c: make(chan time.Time), stopped: make(chan struct{}), when: c.now.Add(d), clk: c, active: true}
	c.timers = append(c.timers, t)
	return t
}

// Advance moves the time forward by d and fires every timer that is due, in deadline order.
// Each fire waits until the timer's owner has received it (or stopped the timer).
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var due, keep []*Timer
	for _, t := range c.timers {
		if t.when.After(now) {
			keep = append(keep, t)
			continue
		}
		t.active = false
		due = append(due, t)
	}
	c.timers = keep
	c.mu.Unlock()
	slices.SortStableFunc(due, func(a, b *Timer) int { return a.when.Compare(b.when) })
	for _, t := range due {
		select {
		case t.c <- now:
			c.fired.Add(1)
		case <-t.stopped:
		}
	}
}

// Fired is the number of timer fires delivered so far.
func (c *Clock) Fired() int64 { return c.fired.Load() }

// Pending is the number of timers waiting to fire.
func (c *Clock) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// Timer is a timer of the fake Clock.
type Timer struct {
	c       chan time.Time
	stopped chan struct{}
	when    time.Time
	clk     *Clock
	active  bool
	closed  bool
}

// C is the channel the fire is sent on.
func (t *Timer) C() <-chan time.Time { return t.c }

// Stop prevents the timer from firing. It reports whether the timer was still waiting.
func (t *Timer) Stop() bool {
	c := t.clk
	c.mu.Lock()
	defer c.mu.Unlock()
	was := t.active
	if was {
		t.active = false
		c.timers = slices.DeleteFunc(c.timers, func(x *Timer) bool { return x == t })
	}
	if !t.closed {
		t.closed = true
		close(t.stopped)
	}
	return was
}

// Starter is a fake scheduler.Starter. It records every start; tests finish attempts by hand.
type Starter struct {
	starts    chan *Attempt
	mu        sync.Mutex
	all       []*Attempt
	delivered atomic.Int64
}

// NewStarter returns an empty Starter.
func NewStarter() *Starter { return &Starter{starts: make(chan *Attempt, 4096)} }

// Start records the attempt and returns its result channel.
func (s *Starter) Start(ctx context.Context, t executor.Task, l executor.Lease) <-chan executor.AttemptResult {
	a := &Attempt{Ctx: ctx, Task: t, Lease: l, res: make(chan executor.AttemptResult, 1), st: s}
	s.mu.Lock()
	s.all = append(s.all, a)
	s.mu.Unlock()
	s.starts <- a
	return a.res
}

// Next returns the next started attempt not returned before, waiting up to timeout.
func (s *Starter) Next(timeout time.Duration) (*Attempt, bool) {
	select {
	case a := <-s.starts:
		return a, true
	case <-time.After(timeout):
		return nil, false
	}
}

// Pending is the number of started attempts Next has not returned yet.
func (s *Starter) Pending() int { return len(s.starts) }

// Started returns every attempt started so far, in start order.
func (s *Starter) Started() []*Attempt {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.all)
}

// Delivered is the number of results sent so far.
func (s *Starter) Delivered() int64 { return s.delivered.Load() }

// Attempt is one recorded start.
type Attempt struct {
	Ctx   context.Context
	Task  executor.Task
	Lease executor.Lease
	res   chan executor.AttemptResult
	st    *Starter
	once  sync.Once
}

// Send delivers r without releasing the lease (an Executor that forgot to). RequestID, Attempt
// and Backend default to the task's. Only the first call has an effect.
func (a *Attempt) Send(r executor.AttemptResult) {
	a.once.Do(func() {
		if r.RequestID == "" {
			r.RequestID = a.Task.RequestID
		}
		if r.Attempt == 0 {
			r.Attempt = a.Task.Attempt
		}
		if r.Backend == "" {
			r.Backend = a.Task.Backend
		}
		a.st.delivered.Add(1)
		a.res <- r
		close(a.res)
	})
}

// Finish releases the lease, as the Executor does, and delivers r.
func (a *Attempt) Finish(r executor.AttemptResult) {
	a.Lease.Release()
	a.Send(r)
}
