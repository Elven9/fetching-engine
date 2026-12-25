package scheduler

import (
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
)

// Metrics is a snapshot of the Scheduler's in-memory counters and gauges (scheduler.md,
// Metrics). There is no exporter in v0.1.
type Metrics struct {
	QueueDepth map[string]int // per pacing key: queued + delayed tasks
	QueueTotal int

	Waits     int64         // tasks that had a first start
	WaitTotal time.Duration // sum of Submit → first start
	WaitMax   time.Duration

	Pools    map[string]PoolUse         // "http", "reader"
	Inflight map[executor.CostClass]int // leases held per cost class

	Pauses           int64 // keys paused (or pause extended) from Retry-After
	StarvationGuards int64 // heavy heads that turned the starvation guard on

	Retries map[string]map[string]int64 // pacing key → reason (error class or code) → count
}

// PoolUse is the use of one pool in weight units.
type PoolUse struct {
	Used     int
	Capacity int
}

type counters struct {
	waits            int64
	waitTotal        time.Duration
	waitMax          time.Duration
	pauses           int64
	starvationGuards int64
	inflight         map[executor.CostClass]int
	retries          map[string]map[string]int64
}

func (c *counters) wait(d time.Duration) {
	c.waits++
	c.waitTotal += d
	c.waitMax = max(c.waitMax, d)
}

func (c *counters) retry(key, reason string) {
	if c.retries[key] == nil {
		c.retries[key] = map[string]int64{}
	}
	c.retries[key][reason]++
}

// Metrics returns a snapshot of the counters. It is on the concrete type only.
func (s *Local) Metrics() Metrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := Metrics{
		QueueDepth:       map[string]int{},
		QueueTotal:       s.total,
		Waits:            s.m.waits,
		WaitTotal:        s.m.waitTotal,
		WaitMax:          s.m.waitMax,
		Pools:            map[string]PoolUse{"http": {s.httpPool.used, s.httpPool.capacity}, "reader": {s.readerPool.used, s.readerPool.capacity}},
		Inflight:         map[executor.CostClass]int{},
		Pauses:           s.m.pauses,
		StarvationGuards: s.m.starvationGuards,
		Retries:          map[string]map[string]int64{},
	}
	for _, k := range s.order {
		if n := len(k.queue) + k.delayed; n > 0 {
			m.QueueDepth[k.name] = n
		}
	}
	for c, n := range s.m.inflight {
		if n > 0 {
			m.Inflight[c] = n
		}
	}
	for k, rs := range s.m.retries {
		m.Retries[k] = map[string]int64{}
		for r, n := range rs {
			m.Retries[k][r] = n
		}
	}
	return m
}
