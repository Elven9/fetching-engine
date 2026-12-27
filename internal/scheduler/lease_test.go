package scheduler_test

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
)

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
