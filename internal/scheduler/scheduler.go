package scheduler

import (
	"container/heap"
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

type entryState int

const (
	stQueued entryState = iota
	stDelayed
	stRunning
	stDone
)

// entry is one submitted request, through all its attempts.
type entry struct {
	ctx       context.Context
	task      executor.Task // the next (or current) attempt
	out       chan FetchResult
	key       *keyState
	state     entryState
	queuedAt  time.Time // when it entered its key queue for the current attempt
	attempts  int       // attempts started
	queueWait time.Duration
	lastWait  time.Duration // queue time of the current (or last) attempt
	headSince time.Time     // when it became the head of its key queue
	guarded   bool          // turned the starvation guard on
	due       time.Time     // delayed: when it goes back to its key queue
	seq       uint64
	heapIdx   int
	stopWatch func() bool
}

// keyState is the queue and limits of one pacing key.
type keyState struct {
	name        string
	maxInflight int
	bucket      bucket
	queue       []*entry
	delayed     int // delayed retries of this key
	inflight    int // leases held
	active      int // attempts started whose result is not processed yet
	pausedUntil time.Time
}

// Local is the in-memory, single-instance Scheduler returned by New.
type Local struct {
	cfg   profile.Engine
	x     Starter
	clock Clock
	obs   Observer
	log   *slog.Logger

	mu         sync.Mutex
	keys       map[string]*keyState
	order      []*keyState // round-robin order
	rrLast     *keyState   // key that started last; the scan resumes after it
	delayed    delayHeap
	seq        uint64
	total      int // queued + delayed
	running    int // attempts started whose result is not processed yet
	httpPool   pool
	readerPool pool
	closing    bool
	idle       chan struct{}
	idleClosed bool

	timer     Timer
	timerAt   time.Time
	timerStop chan struct{}

	inflight map[executor.CostClass]int // leases held per cost class

	// processed counts finished asynchronous events (timer wake-ups, attempt results). Tests
	// use it to wait until the Scheduler has caught up.
	processed atomic.Int64
}

var _ Scheduler = (*Local)(nil)

// New returns a Scheduler with the engine's queue and pool settings. Its dynamic type is *Local,
// which also offers Gauges. obs receives its events (nil = NopObserver); log receives its log
// lines (nil = discard).
func New(cfg profile.Engine, x Starter, clock Clock, obs Observer, log *slog.Logger) Scheduler {
	if obs == nil {
		obs = NopObserver{}
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Local{
		cfg:        cfg,
		x:          x,
		clock:      clock,
		obs:        obs,
		log:        log,
		keys:       map[string]*keyState{},
		httpPool:   newPool(cfg.Pools.HTTP.MaxInflight),
		readerPool: newPool(cfg.Pools.Reader.Capacity),
		idle:       make(chan struct{}),
		inflight:   map[executor.CostClass]int{},
	}
}

type launch struct {
	e    *entry
	task executor.Task
	l    *lease
}

type delivery struct {
	out chan FetchResult
	r   FetchResult
}

// effects are the side effects decided under the lock and carried out after it.
type effects struct {
	logs       []func()
	launches   []launch
	deliveries []delivery
}

// deliver finishes e with r, filling in the attempts and queue time of e.
func (fx *effects) deliver(e *entry, r FetchResult) {
	e.state = stDone
	r.Attempts = e.attempts
	r.QueueWait = e.queueWait
	fx.deliveries = append(fx.deliveries, delivery{e.out, r})
}

// logf adds a log line written after the lock is released.
func (fx *effects) logf(f func()) { fx.logs = append(fx.logs, f) }

// Submit queues t with its caller's context. It never blocks.
func (s *Local) Submit(ctx context.Context, t executor.Task) (<-chan FetchResult, error) {
	if t.Profile == nil {
		t.Profile = profile.BuiltinDefaults()
	}
	out := make(chan FetchResult, 1)
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	if ctx.Err() != nil {
		s.mu.Unlock()
		out <- failedResult(t, executor.ClassCanceled, "context ended before the task was queued")
		close(out)
		return out, nil
	}
	now := s.clock.Now()
	k := s.keyLocked(t, now)
	q := s.cfg.Queue
	if (q.MaxPerKey > 0 && len(k.queue)+k.delayed >= q.MaxPerKey) || (q.MaxTotal > 0 && s.total >= q.MaxTotal) {
		ra := max(k.bucket.wait(now), time.Second)
		s.mu.Unlock()
		return nil, &QueueFullError{RetryAfter: ra}
	}
	e := &entry{ctx: ctx, task: t, out: out, key: k, heapIdx: -1}
	s.enqueueLocked(e, now)
	s.total++
	s.watchLocked(e)
	var fx effects
	s.stepLocked(now, &fx)
	s.mu.Unlock()
	s.apply(&fx)
	return out, nil
}

// Close stops accepting tasks, fails queued and delayed tasks with shutting_down, and waits
// until no attempt is running or ctx ends.
func (s *Local) Close(ctx context.Context) error {
	var fx effects
	s.mu.Lock()
	if !s.closing {
		s.closing = true
		for _, k := range s.order {
			for _, e := range k.queue {
				s.unwatch(e)
				fx.deliver(e, failedResult(e.task, executor.ClassShuttingDown, "scheduler is shutting down"))
			}
			k.queue = nil
			k.delayed = 0
		}
		for _, e := range s.delayed {
			s.unwatch(e)
			fx.deliver(e, failedResult(e.task, executor.ClassShuttingDown, "scheduler is shutting down"))
		}
		s.delayed = nil
		s.total = 0
		s.stopTimerLocked()
		s.checkIdleLocked()
	}
	idle := s.idle
	s.mu.Unlock()
	s.apply(&fx)
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// keyLocked returns the state of t's pacing key, creating it with t's pacing values.
func (s *Local) keyLocked(t executor.Task, now time.Time) *keyState {
	if k, ok := s.keys[t.PacingKey]; ok {
		return k
	}
	p := t.Profile.Pacing
	k := &keyState{
		name:        t.PacingKey,
		maxInflight: max(p.MaxInflight, 1),
		bucket:      newBucket(p.Rate, p.Burst, now),
	}
	s.keys[k.name] = k
	s.order = append(s.order, k)
	return k
}

func (s *Local) enqueueLocked(e *entry, now time.Time) {
	k := e.key
	e.state = stQueued
	e.queuedAt = now
	k.queue = append(k.queue, e)
	if len(k.queue) == 1 {
		e.headSince = now
	}
}

// watchLocked removes e at once when its context ends while it is queued or delayed.
func (s *Local) watchLocked(e *entry) {
	e.stopWatch = context.AfterFunc(e.ctx, func() { s.onContextDone(e) })
}

func (s *Local) unwatch(e *entry) {
	if e.stopWatch != nil {
		e.stopWatch()
		e.stopWatch = nil
	}
}

func (s *Local) onContextDone(e *entry) {
	var fx effects
	s.mu.Lock()
	now := s.clock.Now()
	k := e.key
	switch e.state {
	case stQueued:
		i := slices.Index(k.queue, e)
		k.queue = slices.Delete(k.queue, i, i+1)
		if i == 0 && len(k.queue) > 0 {
			k.queue[0].headSince = now
		}
	case stDelayed:
		heap.Remove(&s.delayed, e.heapIdx)
		k.delayed--
	default:
		s.mu.Unlock()
		return
	}
	s.total--
	e.stopWatch = nil
	fx.deliver(e, failedResult(e.task, executor.ClassCanceled, "context ended while the task was waiting"))
	s.stepLocked(now, &fx)
	s.mu.Unlock()
	s.apply(&fx)
}

// stepLocked moves due retries to their queues, starts whatever may start, drops idle keys and
// arms the wake-up timer.
func (s *Local) stepLocked(now time.Time, fx *effects) {
	s.promoteLocked(now)
	s.dispatchLocked(now, fx)
	s.cleanupLocked(now)
	s.armLocked(now)
}

func (s *Local) promoteLocked(now time.Time) {
	for len(s.delayed) > 0 && !s.delayed[0].due.After(now) {
		e := heap.Pop(&s.delayed).(*entry)
		e.key.delayed--
		s.enqueueLocked(e, now)
	}
}

func (s *Local) poolFor(c executor.CostClass) (*pool, int) {
	switch c {
	case executor.CostLight:
		return &s.readerPool, min(max(s.cfg.Pools.Reader.Weights.Light, 1), s.readerPool.capacity)
	case executor.CostHeavy:
		return &s.readerPool, min(max(s.cfg.Pools.Reader.Weights.Heavy, 1), s.readerPool.capacity)
	default:
		return &s.httpPool, 1
	}
}

// keyAllows reports whether e's key limits hold: context alive, not paused, an in-flight slot
// free and a token available.
func (s *Local) keyAllows(e *entry, now time.Time) bool {
	k := e.key
	return e.ctx.Err() == nil && !now.Before(k.pausedUntil) && k.inflight < k.maxInflight && k.bucket.available(now)
}

// guardLocked reports whether the heavy starvation guard is on: a heavy head has waited longer
// than starvation_after and its key would let it start. The guard stays on until that head
// starts, so a light task never takes the units it was waiting for; it counts as an activation
// when the head does not fit.
func (s *Local) guardLocked(now time.Time, fx *effects) bool {
	starve := s.cfg.Pools.Reader.StarvationAfter
	for _, k := range s.order {
		if len(k.queue) == 0 {
			continue
		}
		e := k.queue[0]
		if e.task.Cost != executor.CostHeavy || now.Sub(e.headSince) < starve || !s.keyAllows(e, now) {
			continue
		}
		if p, w := s.poolFor(e.task.Cost); !p.fits(w) && !e.guarded {
			e.guarded = true
			s.obs.StarvationGuard()
			waited := now.Sub(e.headSince)
			fx.logf(func() { s.log.Info("starvation guard on", "waited_ms", waited.Milliseconds()) })
		}
		return true
	}
	return false
}

// dispatchLocked starts heads round-robin across keys until nothing more can start.
func (s *Local) dispatchLocked(now time.Time, fx *effects) {
	if s.closing {
		return
	}
	for {
		guard := s.guardLocked(now, fx)
		n := len(s.order)
		first := slices.Index(s.order, s.rrLast) + 1 // 0 when rrLast is nil or gone
		started := false
		for i := range n {
			k := s.order[(first+i)%n]
			if len(k.queue) == 0 {
				continue
			}
			e := k.queue[0]
			if !s.keyAllows(e, now) {
				continue
			}
			if guard && e.task.Cost == executor.CostLight {
				continue
			}
			p, w := s.poolFor(e.task.Cost)
			if !p.fits(w) {
				continue
			}
			s.startLocked(e, p, w, now, fx)
			s.rrLast = k
			started = true
			break
		}
		if !started {
			return
		}
	}
}

func (s *Local) startLocked(e *entry, p *pool, w int, now time.Time, fx *effects) {
	k := e.key
	k.bucket.take(now)
	k.inflight++
	k.active++
	p.acquire(w)
	s.inflight[e.task.Cost]++
	k.queue[0] = nil
	k.queue = k.queue[1:]
	if len(k.queue) > 0 {
		k.queue[0].headSince = now
	}
	s.total--
	s.running++
	s.unwatch(e)
	e.state = stRunning
	waited := now.Sub(e.queuedAt)
	e.attempts++
	e.queueWait += waited
	e.lastWait = waited
	s.obs.Started(e.task, waited)
	l := &lease{s: s, key: k, pool: p, w: w, cost: e.task.Cost, done: make(chan struct{})}
	fx.launches = append(fx.launches, launch{e: e, task: e.task, l: l})
}

// cleanupLocked forgets keys that hold nothing and whose bucket is full again, so forgetting
// them never grants extra tokens.
func (s *Local) cleanupLocked(now time.Time) {
	kept := s.order[:0]
	var prev *keyState
	for _, k := range s.order {
		if len(k.queue) == 0 && k.delayed == 0 && k.inflight == 0 && k.active == 0 &&
			!now.Before(k.pausedUntil) && k.bucket.full(now) {
			delete(s.keys, k.name)
			if k == s.rrLast {
				s.rrLast = prev // resume with the key that followed it
			}
			continue
		}
		kept = append(kept, k)
		prev = k
	}
	clear(s.order[len(kept):])
	s.order = kept
}

// armLocked sets the wake-up timer to the earliest future moment something may change: a retry
// due, a pause ending, a token refilled, a heavy head reaching starvation_after.
func (s *Local) armLocked(now time.Time) {
	var next time.Time
	consider := func(t time.Time) {
		if t.After(now) && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	if !s.closing {
		if len(s.delayed) > 0 {
			consider(s.delayed[0].due)
		}
		for _, k := range s.order {
			if len(k.queue) == 0 {
				continue
			}
			consider(k.pausedUntil)
			if w := k.bucket.wait(now); w > 0 {
				consider(now.Add(w))
			}
			if h := k.queue[0]; h.task.Cost == executor.CostHeavy && !h.guarded {
				consider(h.headSince.Add(s.cfg.Pools.Reader.StarvationAfter))
			}
		}
	}
	if next.IsZero() {
		s.stopTimerLocked()
		return
	}
	if s.timer != nil && s.timerAt.Equal(next) {
		return
	}
	s.stopTimerLocked()
	t := s.clock.NewTimer(next.Sub(now))
	stop := make(chan struct{})
	s.timer, s.timerAt, s.timerStop = t, next, stop
	go s.waitTimer(t, stop)
}

func (s *Local) stopTimerLocked() {
	if s.timer == nil {
		return
	}
	s.timer.Stop()
	close(s.timerStop)
	s.timer, s.timerAt, s.timerStop = nil, time.Time{}, nil
}

func (s *Local) waitTimer(t Timer, stop chan struct{}) {
	select {
	case <-t.C():
	case <-stop:
		return
	}
	var fx effects
	s.mu.Lock()
	if s.timer == t {
		s.timer, s.timerAt, s.timerStop = nil, time.Time{}, nil
	}
	s.stepLocked(s.clock.Now(), &fx)
	s.mu.Unlock()
	s.apply(&fx)
	s.processed.Add(1)
}

// apply starts the attempts and sends the results decided under the lock.
func (s *Local) apply(fx *effects) {
	for _, l := range fx.logs {
		l()
	}
	for _, ln := range fx.launches {
		s.launch(ln)
	}
	for _, d := range fx.deliveries {
		d.out <- d.r
		close(d.out)
	}
}

func (s *Local) launch(ln launch) {
	s.watchLease(ln.l, ln.task)
	ch := s.x.Start(ln.e.ctx, ln.task, ln.l)
	go func() {
		res, ok := <-ch
		ln.l.Release() // safety net; a no-op when the Executor already released
		if !ok {
			res = executor.AttemptResult{
				RequestID: ln.task.RequestID,
				Attempt:   ln.task.Attempt,
				Backend:   ln.task.Backend,
				Err:       executor.NewError(executor.ClassInternal, "attempt channel closed without a result"),
			}
		}
		s.onResult(ln.e, ln.task, res)
	}()
}

func (s *Local) onResult(e *entry, t executor.Task, res executor.AttemptResult) {
	var fx effects
	s.mu.Lock()
	now := s.clock.Now()
	s.running--
	e.key.active--
	s.decideLocked(e, t, res, now, &fx)
	s.stepLocked(now, &fx)
	s.checkIdleLocked()
	s.mu.Unlock()
	s.apply(&fx)
	s.processed.Add(1)
}

// decideLocked applies the retry rules (scheduler.md, Retries) to the attempt t that ended
// with res.
func (s *Local) decideLocked(e *entry, t executor.Task, res executor.AttemptResult, now time.Time, fx *effects) {
	r := t.Profile.Retry
	k := e.key
	s.obs.AttemptFinished(t, res)
	s.logAttempt(t, res, e.lastWait, fx)
	// Step 3 runs first so a 429/503 pauses the key whatever happens to this task.
	if d := pauseFor(r, res); d > 0 {
		if until := now.Add(d); until.After(k.pausedUntil) {
			k.pausedUntil = until
			s.obs.Paused(t, d)
			code := res.Target.Code
			fx.logf(func() {
				s.log.Info("key paused", "pacing_key", k.name, "profile", t.Profile.Name,
					"target_code", code, "pause_ms", d.Milliseconds())
			})
		}
	}
	// Step 1.
	if (res.Err != nil && res.Err.Class == executor.ClassCanceled) || e.ctx.Err() != nil || s.closing {
		fx.deliver(e, finalResult(t, res, false))
		return
	}
	// Step 2.
	reason, retryable := retryReason(r.On, res)
	if !retryable {
		fx.deliver(e, finalResult(t, res, false))
		return
	}
	// Step 4.
	if t.Attempt >= r.MaxAttempts || res.RetryAfter > r.Max {
		fx.deliver(e, finalResult(t, res, true))
		return
	}
	// Steps 5 and 6.
	delay := retryDelay(r, t.Attempt, res.RetryAfter)
	e.task = t.Next()
	e.state = stDelayed
	e.due = now.Add(delay)
	s.obs.Retried(t, reason, delay)
	next := e.task.Attempt
	fx.logf(func() {
		s.log.Debug("retry scheduled", "request_id", t.RequestID, "attempt", next,
			"reason", reason, "delay_ms", delay.Milliseconds())
	})
	s.seq++
	e.seq = s.seq
	heap.Push(&s.delayed, e)
	k.delayed++
	s.total++
	s.watchLocked(e)
}

// logAttempt logs the end of attempt t: "attempt finished" in debug mode, and "attempt failed"
// for the error classes that point at the engine or its backends (logging.md, Event Catalog).
// Target failures are left to the request summary line.
func (s *Local) logAttempt(t executor.Task, res executor.AttemptResult, waited time.Duration, fx *effects) {
	backend := res.Backend
	if backend == "" {
		backend = t.Backend
	}
	if s.log.Enabled(context.Background(), slog.LevelDebug) {
		outcome := attemptOutcome(res)
		fx.logf(func() {
			s.log.Debug("attempt finished", "request_id", t.RequestID, "attempt", t.Attempt,
				"backend", string(backend), "cost", string(t.Cost), "outcome", outcome,
				"target_code", res.Target.Code, "duration_ms", res.Duration.Milliseconds(),
				"queue_wait_ms", waited.Milliseconds())
		})
	}
	if res.Err == nil {
		return
	}
	var level slog.Level
	switch res.Err.Class {
	case executor.ClassInternal, executor.ClassReaderContract:
		level = slog.LevelError
	case executor.ClassBackendUnavailable:
		level = slog.LevelWarn
	default:
		return
	}
	fx.logf(func() {
		s.log.Log(context.Background(), level, "attempt failed", "request_id", t.RequestID,
			"attempt", t.Attempt, "backend", string(backend), "error_class", string(res.Err.Class),
			"error", res.Err.Message)
	})
}

// attemptOutcome is the outcome of an attempt as in metrics.md attempts_total: the target class
// when the target answered (an unknown class without an error counts as ok), else the error
// class.
func attemptOutcome(res executor.AttemptResult) string {
	switch c := res.Target.Class; c {
	case executor.TargetOK, executor.TargetClientError, executor.TargetServerError:
		return string(c)
	}
	if res.Err == nil {
		return string(executor.TargetOK)
	}
	return string(res.Err.Class)
}

func (s *Local) checkIdleLocked() {
	if s.closing && s.running == 0 && !s.idleClosed {
		s.idleClosed = true
		close(s.idle)
	}
}

// lease is one in-flight slot of a key plus weight units of a pool.
type lease struct {
	s        *Local
	key      *keyState
	pool     *pool
	w        int
	cost     executor.CostClass
	released bool
	done     chan struct{}
}

// Release gives the slot and pool units back. Calling it again is a no-op.
func (l *lease) Release() {
	s := l.s
	var fx effects
	s.mu.Lock()
	if l.released {
		s.mu.Unlock()
		return
	}
	l.released = true
	close(l.done)
	l.key.inflight--
	l.pool.release(l.w)
	s.inflight[l.cost]--
	s.stepLocked(s.clock.Now(), &fx)
	s.mu.Unlock()
	s.apply(&fx)
}

// leaseLimit is the longest backend deadline plus 30s.
func leaseLimit(p *profile.Profile) time.Duration {
	return max(p.HTTP.Timeout, p.Reader.Timeout+15*time.Second) + 30*time.Second
}

// watchLease logs, in debug mode, a lease held longer than leaseLimit.
func (s *Local) watchLease(l *lease, t executor.Task) {
	if !s.log.Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	limit := leaseLimit(t.Profile)
	tm := s.clock.NewTimer(limit)
	go func() {
		select {
		case <-tm.C():
			s.mu.Lock()
			held := !l.released
			s.mu.Unlock()
			if held {
				s.log.Debug("lease held too long", "request_id", t.RequestID,
					"attempt", t.Attempt, "pacing_key", t.PacingKey, "cost", string(t.Cost), "limit", limit)
			}
			s.processed.Add(1)
		case <-l.done:
			tm.Stop()
		}
	}()
}
