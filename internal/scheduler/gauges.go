package scheduler

import (
	"github.com/Elven9/fetch-engine/internal/executor"
)

// Gauges is a snapshot of the Scheduler's current state (metrics.md, Changes to v0.1
// Components). Cumulative values are reported through the Observer instead.
type Gauges struct {
	Queued        map[string]int             // profile → tasks waiting in a key queue
	Delayed       map[string]int             // profile → tasks in retry backoff
	QueueTotal    int                        // queued + delayed, all profiles
	QueueMaxTotal int                        // engine.queue.max_total
	Pools         map[string]PoolUse         // "http", "reader", in weight units
	Inflight      map[executor.CostClass]int // leases held per cost class
	PausedKeys    int                        // keys currently paused
}

// PoolUse is the use of one pool in weight units.
type PoolUse struct {
	Used     int
	Capacity int
}

// Gauges returns a snapshot taken under the Scheduler lock; its cost is O(keys + queued tasks).
// Profiles are named by Profile.Name ("default" for the built-in defaults); maps hold only
// non-zero entries. It is on the concrete type only.
func (s *Local) Gauges() Gauges {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	g := Gauges{
		Queued:        map[string]int{},
		Delayed:       map[string]int{},
		QueueTotal:    s.total,
		QueueMaxTotal: s.cfg.Queue.MaxTotal,
		Pools: map[string]PoolUse{
			"http":   {s.httpPool.used, s.httpPool.capacity},
			"reader": {s.readerPool.used, s.readerPool.capacity},
		},
		Inflight: map[executor.CostClass]int{},
	}
	for _, k := range s.order {
		for _, e := range k.queue {
			g.Queued[e.task.Profile.Name]++
		}
		if now.Before(k.pausedUntil) {
			g.PausedKeys++
		}
	}
	for _, e := range s.delayed {
		g.Delayed[e.task.Profile.Name]++
	}
	for c, n := range s.inflight {
		if n > 0 {
			g.Inflight[c] = n
		}
	}
	return g
}
