package scheduler_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
)

// wantLog checks that exactly one line with msg was logged, at level, with the given fields.
// JSON numbers decode as float64.
func (e *env) wantLog(msg, level string, fields map[string]any) {
	e.t.Helper()
	lines := e.logs(msg)
	if len(lines) != 1 {
		e.t.Fatalf("%d %q lines, want 1; log:\n%s", len(lines), msg, e.buf.String())
	}
	l := lines[0]
	if l["level"] != level {
		e.t.Fatalf("%q level = %v, want %s", msg, l["level"], level)
	}
	for k, v := range fields {
		if l[k] != v {
			e.t.Fatalf("%q %s = %v (%T), want %v; line %v", msg, k, l[k], l[k], v, l)
		}
	}
}

func TestAttemptFinishedIsLoggedInDebugMode(t *testing.T) {
	e := newEnvLevel(t, slog.LevelDebug)
	p := prof(pacing(1, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.nextIs("a")
	ch := e.submit(task("b", "k", executor.CostHTTP, p))
	e.advance(1500 * time.Millisecond)
	res := codeRes(404, 0)
	res.Duration = 250 * time.Millisecond
	e.nextIs("b").Finish(res)
	recv(t, ch)
	e.wantLog("attempt finished", "DEBUG", map[string]any{
		"request_id": "b", "attempt": 1.0, "backend": "http", "cost": "http", "outcome": "client_error",
		"target_code": 404.0, "duration_ms": 250.0, "queue_wait_ms": 1500.0,
	})
}

func TestAttemptFinishedOutcomeIsErrorClassWithoutResponse(t *testing.T) {
	e := newEnvLevel(t, slog.LevelDebug)
	ch := e.submit(task("a", "k", executor.CostHeavy, prof(retryOn())))
	e.nextIs("a").Finish(failRes(executor.ClassTargetTimeout))
	recv(t, ch)
	e.wantLog("attempt finished", "DEBUG", map[string]any{
		"backend": "reader", "cost": "heavy", "outcome": "target_timeout", "target_code": 0.0,
	})
}

func TestAttemptFinishedOutcomeIsOkForUnknownTargetWithContent(t *testing.T) {
	e := newEnvLevel(t, slog.LevelDebug)
	ch := e.submit(task("a", "k", executor.CostLight, prof()))
	res := okRes()
	res.Target = executor.TargetStatus{Class: executor.TargetUnknown}
	e.nextIs("a").Finish(res)
	recv(t, ch)
	e.wantLog("attempt finished", "DEBUG", map[string]any{"outcome": "ok"})
}

func TestAttemptFinishedIsNotLoggedAtInfo(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a").Finish(okRes())
	recv(t, ch)
	if n := len(e.logs("attempt finished")); n != 0 {
		t.Fatalf("%d attempt finished lines at info, want 0", n)
	}
}

func TestAttemptFailedLevelDependsOnClass(t *testing.T) {
	for _, tc := range []struct {
		class executor.Class
		level string // "" = not logged
	}{
		{executor.ClassInternal, "ERROR"},
		{executor.ClassReaderContract, "ERROR"},
		{executor.ClassBackendUnavailable, "WARN"},
		{executor.ClassTargetUnreachable, ""},
		{executor.ClassTargetTimeout, ""},
		{executor.ClassBodyTooLarge, ""},
	} {
		t.Run(string(tc.class), func(t *testing.T) {
			e := newEnv(t)
			ch := e.submit(task("a", "k", executor.CostLight, prof(retryOn())))
			e.nextIs("a").Finish(failRes(tc.class))
			recv(t, ch)
			if tc.level == "" {
				if n := len(e.logs("attempt failed")); n != 0 {
					t.Fatalf("%d attempt failed lines, want 0", n)
				}
				return
			}
			e.wantLog("attempt failed", tc.level, map[string]any{
				"request_id": "a", "attempt": 1.0, "backend": "reader",
				"error_class": string(tc.class), "error": "test",
			})
		})
	}
}

func TestRetryScheduledIsLoggedInDebugMode(t *testing.T) {
	e := newEnvLevel(t, slog.LevelDebug)
	e.submit(task("a", "k", executor.CostHTTP, prof(retryOn("502"))))
	e.nextIs("a").Finish(codeRes(502, 0))
	e.settle()
	e.wantLog("retry scheduled", "DEBUG", map[string]any{
		"request_id": "a", "attempt": 2.0, "reason": "502", "delay_ms": 2000.0,
	})
}

func TestKeyPausedIsLogged(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof(retryOn())))
	e.nextIs("a").Finish(codeRes(429, 5*time.Second))
	recv(t, ch)
	e.wantLog("key paused", "INFO", map[string]any{
		"pacing_key": "k", "profile": "default", "target_code": 429.0, "pause_ms": 5000.0,
	})
}

func TestStarvationGuardOnIsLogged(t *testing.T) {
	e, finish := starvationSetup(t)
	e.advance(10 * time.Second)
	e.wantLog("starvation guard on", "INFO", map[string]any{"waited_ms": 10000.0})
	for _, f := range finish {
		f()
	}
}

func TestLeaseHeldTooLongIsLoggedInDebugMode(t *testing.T) {
	e := newEnvLevel(t, slog.LevelDebug)
	e.submit(task("a", "k", executor.CostHTTP, prof())) // HTTP 30s, Reader 30s: limit 75s
	e.nextIs("a")
	e.advance(74 * time.Second)
	if n := len(e.logs("lease held too long")); n != 0 {
		t.Fatal("logged before the limit")
	}
	e.advance(time.Second)
	e.wantLog("lease held too long", "DEBUG", map[string]any{"request_id": "a", "attempt": 1.0, "pacing_key": "k"})
}

func TestLeaseIsNotWatchedAtInfo(t *testing.T) {
	e := newEnv(t)
	e.submit(task("a", "k", executor.CostHTTP, prof()))
	e.nextIs("a")
	e.advance(time.Hour)
	if n := len(e.logs("lease held too long")); n != 0 {
		t.Fatalf("%d lease lines at info, want 0", n)
	}
}
