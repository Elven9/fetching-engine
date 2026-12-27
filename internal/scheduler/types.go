// Package scheduler decides when a task may run and whether it runs again (scheduler.md).
package scheduler

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
)

// Scheduler queues tasks, enforces limits, starts attempts and decides on retries.
type Scheduler interface {
	// Submit queues a task with its caller's context. It never blocks.
	// On success the channel receives exactly one FetchResult (buffer 1) and is then closed.
	// Errors: *QueueFullError (errors.Is ErrQueueFull), ErrClosed.
	Submit(ctx context.Context, t executor.Task) (<-chan FetchResult, error)

	// Close stops accepting tasks and finishes every queued or delayed task with
	// Err{shutting_down}. It returns when no attempt is running, or when ctx ends.
	Close(ctx context.Context) error
}

// Starter is the Executor as the Scheduler sees it.
type Starter interface {
	Start(ctx context.Context, t executor.Task, l executor.Lease) <-chan executor.AttemptResult
}

// Clock is injected so the Scheduler can be tested with a fake clock.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

// Timer is the part of *time.Timer the Scheduler uses.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

var (
	ErrQueueFull = errors.New("queue full")
	ErrClosed    = errors.New("scheduler closed")
)

// QueueFullError is returned by Submit when a queue bound is reached.
type QueueFullError struct{ RetryAfter time.Duration }

func (e *QueueFullError) Error() string {
	return "queue full, retry after " + strconv.FormatFloat(e.RetryAfter.Seconds(), 'f', -1, 64) + "s"
}

func (e *QueueFullError) Is(target error) bool { return target == ErrQueueFull }

type State string

const (
	StateDone   State = "done"
	StateFailed State = "failed"
)

type Flag string

// Flags, in the order they appear in FetchResult.Flags.
const (
	FlagTargetError        Flag = "target_error"
	FlagSessionExpired     Flag = "session_expired"
	FlagBackendUnavailable Flag = "backend_unavailable"
	FlagRetriesExhausted   Flag = "retries_exhausted"
)

// FetchResult is the final result of one request, built from the last AttemptResult.
type FetchResult struct {
	RequestID string
	State     State  // done | failed
	Flags     []Flag // ordered as the constants above, no duplicates
	Backend   executor.BackendKind
	Target    executor.TargetStatus
	FinalURL  string            // "" when failed
	Content   *executor.Content // nil when failed
	Err       *executor.Error   // nil when done

	Attempts  int           // attempts made, ≥ 1 when an attempt started; 0 when removed before the first start
	QueueWait time.Duration // sum of queue time over all attempts, backoff excluded
}
