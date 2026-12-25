# Component: Scheduler

Status: final (2026-12-25). Parent: [v0.1-design.md](../../v0.1-design.md).

## Responsibility

Decide **when** a task may run and **whether it runs again**. It:

- queues each task together with the caller's context;
- enforces rate limits, per-key in-flight caps and pool capacity;
- starts each attempt on the Executor with a `Lease`;
- decides on retries from the profile's `retry` policy;
- builds the final, caller-facing `FetchResult` and delivers it.

It never touches the network, secrets, backends or the blob store. Time comes from an injected
`Clock`, so it can be tested with a fake clock and a fake Executor.

## Interface

```go
package scheduler

type Scheduler interface {
    // Submit queues a task with its caller's context. It never blocks.
    // On success the channel receives exactly one FetchResult (buffer 1) and is then closed.
    // Errors: ErrQueueFull (with RetryAfter), ErrClosed.
    Submit(ctx context.Context, t executor.Task) (<-chan FetchResult, error)

    // Close stops accepting tasks and finishes every queued or delayed task with
    // Err{shutting_down}. It returns when no attempt is running, or when ctx ends.
    Close(ctx context.Context) error
}

// Starter is the Executor as the Scheduler sees it (executor.md).
type Starter interface {
    Start(ctx context.Context, t executor.Task, l executor.Lease) <-chan executor.AttemptResult
}

func New(cfg profile.Engine, x Starter, clock Clock) Scheduler

type Clock interface {
    Now() time.Time
    NewTimer(d time.Duration) Timer
}

type QueueFullError struct{ RetryAfter time.Duration } // errors.Is(err, ErrQueueFull)
```

### FetchResult

The final result of one request, built from the **last** `executor.AttemptResult`. The API
response is this plus the blob ref the API handler adds for `stored` (api-server.md).

```go
type FetchResult struct {
    RequestID string
    State     State                 // done | failed
    Flags     []Flag                // ordered as in the table below, no duplicates
    Backend   executor.BackendKind
    Target    executor.TargetStatus
    FinalURL  string                // "" when failed
    Content   *executor.Content     // nil when failed
    Err       *executor.Error       // nil when done
}
```

- `State`: `done` when the last attempt had a response (`Content` set, even for a target
  4xx/5xx). `failed` when it had an `Err`.
- The Scheduler's own error classes, added to executor.md's list: `shutting_down` (Close), and
  `canceled` also for a task removed from the queue.

| Flag | Set when |
|---|---|
| `target_error` | `Target.Class` is `client_error` or `server_error` |
| `session_expired` | the last attempt's `SessionExpired` |
| `backend_unavailable` | the last attempt's `Err.Class` is `backend_unavailable` |
| `retries_exhausted` | the last attempt matched `retry.on`, but the Scheduler gave up (attempts spent, or `Retry-After` beyond `retry.max`) |

## Limits

A task is started only when **all** of these hold at the same moment:

| Limit | Scope | Config |
|---|---|---|
| Rate (token bucket) | `PacingKey` | profile `pacing.rate`, `pacing.burst` |
| In-flight per key | `PacingKey` | profile `pacing.max_inflight` |
| Pool capacity | cost class | `engine.pools.http.max_inflight`; `engine.pools.reader.capacity` with weights `light` / `heavy` |
| Pause | `PacingKey` | set from `Retry-After` (see Retries) |

- The `Lease` holds one in-flight slot of the key and `weight(cost)` units of the pool (the
  weight of `http` is 1).
- A token is used up when the attempt starts, and is **not** returned on release.
- **Reader weights: `light: 1`, `heavy: 3`, `capacity` = 2 × the CPUs given to Reader** (8 for 4
  CPUs). Basis: see Reader Load Test.
- Per-key settings come from the task's profile. Profiles that share a `pacing.key` have equal
  pacing values, which profile loading enforces (admission.md).

## Behavior

- **Queues.** One FIFO queue per `PacingKey`. Within a key the order is strict: a task never
  overtakes an earlier task of the same key.
- **Fairness across keys.** Round-robin over keys whose head task is runnable. One slow or paused
  host never blocks the others.
- **Heavy starvation guard.** With a weighted Reader pool, a stream of `light` tasks could keep
  a `heavy` head from ever fitting. When a heavy head has waited longer than
  `engine.pools.reader.starvation_after` (default 10s), the Reader pool stops starting `light`
  tasks until the heavy one fits.
- **Starting an attempt.** Take the token and the slots, build the lease, call
  `Start(ctx, task, lease)` with the task's own context, and wait on the attempt channel in a
  goroutine. When the result arrives, call `Release` again as a safety net (a no-op if the
  Executor already released).
- **Context.** Each queued or delayed task watches its context (e.g. `context.AfterFunc`). When
  it ends, the task is removed at once and its channel receives `failed` with `Err{canceled}`.
  It never takes a token or a slot. A running attempt is cancelled by the Executor through the same
  context.
- **Backpressure.** `Submit` fails fast with `ErrQueueFull` when the key's queue
  (`queue.max_per_key`) or the total (`queue.max_total`) is full. `RetryAfter` is the key's time
  until its next token, at least 1s. Delayed retries count toward both bounds, but a retry is
  never refused: an accepted task is never dropped.
- **Delivery.** The result channel has a buffer of 1 and gets exactly one send. It never blocks,
  even when the caller has gone.
- **Lease safety.** Releasing twice is a no-op. A lease that is never released is a bug. A debug
  mode logs leases held longer than the longest backend deadline plus 30s.
- **Single instance, in memory.** All state is in memory. A restart loses queued tasks, but their
  callers' connections are gone too. Token buckets start full.

## Reader Load Test

Measured on 2026-12-25 on the test Reader (host `ews`: 4 CPUs, 7.4 GB, no container limits).
Distinct Wikipedia articles were used. Heavy means `engine: browser`; light means `engine: curl`
with `respond_timing: html`.

| | Throughput at saturation | Saturates at | CPU per request | Peak memory per request |
|---|---|---|---|---|
| heavy | 0.6–0.7 req/s | 2–4 concurrent | 4.6–7.5 CPU-s | 180–375 MB |
| light | 1.4–1.6 req/s | 4–8 concurrent | ~2.3 CPU-s | 90–135 MB |

- **CPU is the limit.** Past saturation, more concurrency only adds latency. At 8 heavy, the
  median was 12s and the slowest 16s, with no extra throughput. So the pool should stop near
  saturation and leave the waiting to the Scheduler's queues, where waiting stays fair and can be
  cancelled.
- A heavy request costs about 3 light ones in both CPU and memory, hence `heavy: 3`. Light
  saturates at about 2 per CPU, hence `capacity` = 2 × CPUs.
- **Retained memory.** After load, Reader's anonymous memory stayed at 3.2–3.5 GB (690 MB fresh)
  and didn't go back down. A 4 GB container limit would leave room for only about two heavy
  requests on top of that. The Reader deployment's memory limit has to account for it; the
  deployment itself is out of scope.
- These numbers come from one site and one machine. Re-measure when Reader's CPUs or image change.

## Retries

After each attempt the Scheduler decides, in this order:

1. If the attempt is `canceled`, the context is done, or the Scheduler is closing: the attempt is
   final, with no retry and no `retries_exhausted`.
2. **Retryable** means `Err.Class` is in `retry.on`, or the attempt has a response and its
   `Target.Code`, as a string, is in `retry.on`. Not retryable → final.
3. **Pause.** If `RetryAfter > 0` and `Target.Code` is 429 or 503, the key is paused until
   `now + min(RetryAfter, retry.max)`, whether or not this task retries. This protects the
   other tasks of the host. There is no adaptive pacing in v0.1: a key's rate never changes at
   runtime, and only the pause and profile tuning react to 429s.
4. **Budget.** If `Attempt >= retry.max_attempts`, or `RetryAfter > retry.max`: final, with
   `retries_exhausted`.
5. **Delay.**
   - `exponential`: `min(retry.max, retry.base × 2^(Attempt−1))`.
   - `constant`: `retry.base`.
   - Then `max(delay, RetryAfter)`.
   - No jitter: the token bucket already spreads retries out.
6. **Requeue.** `task.Next()` waits in a timer heap until the delay has passed, then goes to the
   **tail** of its key's queue. It needs a new token, so retries never exceed the host's rate.
   Reason for the tail: a retry has already waited out its backoff, and it must not jump ahead of
   other callers' tasks.

The final `FetchResult` is always built from the last attempt. Earlier attempts are only logged.

## Close

1. `Submit` returns `ErrClosed` from now on.
2. Every queued or delayed task gets `failed` with `Err{shutting_down}`.
3. Running attempts continue until they finish or their context ends. Their results are final
   (step 1 of Retries).
4. `Close` returns when nothing is running, or with `ctx.Err()` when `ctx` ends first.

## Errors

| Error | Returned by | Meaning | Caller (API handler) |
|---|---|---|---|
| `ErrQueueFull` | `Submit` | A queue bound was reached. Comes with `RetryAfter` | 429 `queue_full` with `Retry-After` |
| `ErrClosed` | `Submit` | Shutting down | 503 `shutting_down` |

There are no other errors. Failures of a task arrive as a `failed` `FetchResult`.

## Metrics

- Queue depth, per key and in total.
- Wait time from Submit to the first start.
- Pool use per cost class.
- Pause and starvation-guard activations.
- Retries per key and per reason.

## Implementation Plan

1. Token bucket and weighted pool, with a fake clock.
2. Key queues, round-robin and the starvation guard, tested with a fake `Starter`.
3. Context removal, retries, pause and Close. Each rule in Retries gets its own test.

## Open Questions

None for now.
