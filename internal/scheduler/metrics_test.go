package scheduler_test

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

func TestMetricsReportQueueDepthAndPoolUse(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.submit(task("r", "kr", executor.CostHeavy, prof()))
	e.next()
	e.next()
	m := e.local().Metrics()
	if m.QueueDepth["k"] != 1 || m.QueueTotal != 1 {
		t.Fatalf("queue depth = %v total %d, want k:1 total 1", m.QueueDepth, m.QueueTotal)
	}
	if m.Pools["http"] != (scheduler.PoolUse{Used: 1, Capacity: 32}) || m.Pools["reader"] != (scheduler.PoolUse{Used: 3, Capacity: 8}) {
		t.Fatalf("pools = %v", m.Pools)
	}
	if m.Inflight[executor.CostHTTP] != 1 || m.Inflight[executor.CostHeavy] != 1 {
		t.Fatalf("inflight = %v", m.Inflight)
	}
}

func TestMetricsWaitTimeIsSubmitToFirstStart(t *testing.T) {
	e := newEnv(t)
	p := prof(pacing(1, 1, 10))
	e.submit(task("a", "k", executor.CostHTTP, p))
	e.submit(task("b", "k", executor.CostHTTP, p))
	e.nextIs("a")
	e.advance(time.Second)
	e.nextIs("b")
	m := e.local().Metrics()
	if m.Waits != 2 || m.WaitTotal != time.Second || m.WaitMax != time.Second {
		t.Fatalf("waits = %d total %v max %v, want 2, 1s, 1s", m.Waits, m.WaitTotal, m.WaitMax)
	}
}

func TestMetricsCountRetriesPerKeyAndReason(t *testing.T) {
	e := newEnv(t)
	e.submit(task("a", "k", executor.CostHTTP, prof(retryOn("backend_unavailable", "502"))))
	e.nextIs("a").Finish(failRes(executor.ClassBackendUnavailable))
	e.settle()
	e.advance(2 * time.Second)
	e.nextIs("a").Finish(codeRes(502, 0))
	e.settle()
	r := e.local().Metrics().Retries["k"]
	if r["backend_unavailable"] != 1 || r["502"] != 1 {
		t.Fatalf("retries = %v", r)
	}
}

func TestMetricsCountPauses(t *testing.T) {
	e := newEnv(t)
	ch := e.submit(task("a", "k", executor.CostHTTP, prof(retryOn())))
	e.nextIs("a").Finish(codeRes(429, 5*time.Second))
	recv(t, ch)
	if n := e.local().Metrics().Pauses; n != 1 {
		t.Fatalf("Pauses = %d, want 1", n)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestLeaseHeldTooLongIsLoggedInDebugMode(t *testing.T) {
	var buf syncBuffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	e := newEnv(t)
	e.submit(task("a", "k", executor.CostHTTP, prof())) // HTTP 30s, Reader 30s: limit 75s
	e.nextIs("a")
	e.advance(74 * time.Second)
	if strings.Contains(buf.String(), "lease held too long") {
		t.Fatal("logged before the limit")
	}
	e.advance(time.Second)
	if !strings.Contains(buf.String(), "lease held too long") {
		t.Fatalf("no log after the limit; log: %s", buf.String())
	}
}
