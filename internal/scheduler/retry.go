package scheduler

import (
	"slices"
	"strconv"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

// retryReason reports whether an attempt matches retry.on, and the matching entry: the error
// class, or the target code as a string when the attempt had a response.
func retryReason(on []string, res executor.AttemptResult) (string, bool) {
	if res.Err != nil && slices.Contains(on, string(res.Err.Class)) {
		return string(res.Err.Class), true
	}
	if res.Content != nil {
		if code := strconv.Itoa(res.Target.Code); slices.Contains(on, code) {
			return code, true
		}
	}
	return "", false
}

// pauseFor is how long a key is paused after res, or 0 for no pause: Retry-After capped at
// retry.max, on a 429 or 503.
func pauseFor(r profile.Retry, res executor.AttemptResult) time.Duration {
	if res.RetryAfter <= 0 || (res.Target.Code != 429 && res.Target.Code != 503) {
		return 0
	}
	return min(res.RetryAfter, r.Max)
}

// retryDelay is the wait before the retry of attempt number attempt (the one that just failed).
func retryDelay(r profile.Retry, attempt int, retryAfter time.Duration) time.Duration {
	var d time.Duration
	if r.Backoff == profile.BackoffConstant {
		d = r.Base
	} else {
		d = r.Base
		for i := 1; i < attempt && d > 0 && d < r.Max; i++ {
			d *= 2
		}
		d = min(d, r.Max)
	}
	return max(d, retryAfter)
}

// finalResult builds the caller-facing result from the last attempt.
func finalResult(t executor.Task, res executor.AttemptResult, exhausted bool) FetchResult {
	fr := FetchResult{
		RequestID: res.RequestID,
		Backend:   res.Backend,
		Target:    res.Target,
	}
	if fr.RequestID == "" {
		fr.RequestID = t.RequestID
	}
	if fr.Backend == "" {
		fr.Backend = t.Backend
	}
	if res.Content != nil {
		fr.State = StateDone
		fr.FinalURL = res.FinalURL
		fr.Content = res.Content
	} else {
		fr.State = StateFailed
		fr.Err = res.Err
		if fr.Err == nil {
			fr.Err = executor.NewError(executor.ClassInternal, "attempt had neither content nor error")
		}
	}
	if fr.Target.Class == executor.TargetClientError || fr.Target.Class == executor.TargetServerError {
		fr.Flags = append(fr.Flags, FlagTargetError)
	}
	if res.SessionExpired {
		fr.Flags = append(fr.Flags, FlagSessionExpired)
	}
	if fr.Err != nil && fr.Err.Class == executor.ClassBackendUnavailable {
		fr.Flags = append(fr.Flags, FlagBackendUnavailable)
	}
	if exhausted {
		fr.Flags = append(fr.Flags, FlagRetriesExhausted)
	}
	return fr
}

// failedResult is a result the Scheduler makes itself for a task that never got (another)
// attempt: removed from the queue, or shut down.
func failedResult(t executor.Task, c executor.Class, msg string) FetchResult {
	return FetchResult{
		RequestID: t.RequestID,
		State:     StateFailed,
		Backend:   t.Backend,
		Target:    executor.TargetStatus{Class: executor.TargetUnknown},
		Err:       executor.NewError(c, msg),
	}
}
