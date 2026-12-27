package scheduler

import (
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
)

// Observer receives the Scheduler's events for counters and histograms (metrics.md, Observer
// Interfaces). Methods are called with the Scheduler's lock held: they must not block, do I/O or
// call back into the Scheduler.
type Observer interface {
	// Started is called at each attempt start. waited is the time t spent in its key's queue for
	// this attempt: from Submit, or from the requeue after its backoff, to the start. Backoff
	// time is not included.
	Started(t executor.Task, waited time.Duration)
	// AttemptFinished is called with each attempt result, before the retry decision.
	AttemptFinished(t executor.Task, r executor.AttemptResult)
	// Retried is called when a retry of the attempt t is scheduled. reason is the retry.on entry
	// that matched (error class or code); delay is the chosen backoff.
	Retried(t executor.Task, reason string, delay time.Duration)
	// Paused is called when t's key is paused, or its pause extended, for d from Retry-After.
	Paused(t executor.Task, d time.Duration)
	// StarvationGuard is called when a heavy head turns the starvation guard on.
	StarvationGuard()
}

// NopObserver is an Observer that does nothing. New uses it when no Observer is given.
type NopObserver struct{}

var _ Observer = NopObserver{}

func (NopObserver) Started(executor.Task, time.Duration)                  {}
func (NopObserver) AttemptFinished(executor.Task, executor.AttemptResult) {}
func (NopObserver) Retried(executor.Task, string, time.Duration)          {}
func (NopObserver) Paused(executor.Task, time.Duration)                   {}
func (NopObserver) StarvationGuard()                                      {}
