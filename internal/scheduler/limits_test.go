package scheduler

import (
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/profile"
)

var t0 = time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

func TestBucketStartsFull(t *testing.T) {
	b := newBucket(1, 3, t0)
	for i := range 3 {
		if !b.take(t0) {
			t.Fatalf("take %d failed on a fresh bucket of burst 3", i+1)
		}
	}
	if b.take(t0) {
		t.Fatal("took a 4th token from a bucket of burst 3")
	}
}

func TestBucketRefillsAtRate(t *testing.T) {
	b := newBucket(2, 1, t0)
	b.take(t0)
	if b.available(t0.Add(499 * time.Millisecond)) {
		t.Fatal("token available before 1/rate")
	}
	if !b.available(t0.Add(500 * time.Millisecond)) {
		t.Fatal("no token after 1/rate")
	}
}

func TestBucketNeverExceedsBurst(t *testing.T) {
	b := newBucket(1, 2, t0)
	later := t0.Add(time.Hour)
	b.take(later)
	b.take(later)
	if b.take(later) {
		t.Fatal("bucket held more than burst tokens after a long idle time")
	}
}

func TestBucketWaitIsTimeToNextToken(t *testing.T) {
	b := newBucket(0.25, 1, t0)
	if w := b.wait(t0); w != 0 {
		t.Fatalf("wait on a full bucket = %v, want 0", w)
	}
	b.take(t0)
	if w := b.wait(t0.Add(time.Second)); w != 3*time.Second {
		t.Fatalf("wait = %v, want 3s", w)
	}
}

func TestBucketTimerAtWaitFindsToken(t *testing.T) {
	b := newBucket(3, 1, t0)
	b.take(t0)
	if !b.available(t0.Add(b.wait(t0))) {
		t.Fatal("no token at now+wait")
	}
}

func TestPoolFitsUpToCapacityByWeight(t *testing.T) {
	p := newPool(4)
	p.acquire(3)
	if !p.fits(1) {
		t.Fatal("weight 1 does not fit 3/4")
	}
	if p.fits(2) {
		t.Fatal("weight 2 fits 3/4")
	}
	p.release(3)
	if !p.fits(4) {
		t.Fatal("full capacity does not fit an empty pool")
	}
}

func TestRetryDelayFormula(t *testing.T) {
	exp := profile.Retry{Backoff: profile.BackoffExponential, Base: 2 * time.Second, Max: 10 * time.Second}
	con := profile.Retry{Backoff: profile.BackoffConstant, Base: 2 * time.Second, Max: 10 * time.Second}
	tests := []struct {
		name       string
		r          profile.Retry
		attempt    int
		retryAfter time.Duration
		want       time.Duration
	}{
		{"exponential first", exp, 1, 0, 2 * time.Second},
		{"exponential doubles", exp, 2, 0, 4 * time.Second},
		{"exponential third", exp, 3, 0, 8 * time.Second},
		{"exponential capped at max", exp, 4, 0, 10 * time.Second},
		{"exponential huge attempt", exp, 200, 0, 10 * time.Second},
		{"constant", con, 3, 0, 2 * time.Second},
		{"retry-after wins when longer", exp, 1, 7 * time.Second, 7 * time.Second},
		{"delay wins when longer", exp, 3, time.Second, 8 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := retryDelay(tt.r, tt.attempt, tt.retryAfter); got != tt.want {
				t.Fatalf("retryDelay = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLeaseLimitIsLongestBackendDeadlinePlus30s(t *testing.T) {
	p := profile.BuiltinDefaults()
	p.HTTP.Timeout = 30 * time.Second
	p.Reader.Timeout = 30 * time.Second
	if got := leaseLimit(p); got != 75*time.Second {
		t.Fatalf("leaseLimit = %v, want 75s", got)
	}
	p.HTTP.Timeout = 2 * time.Minute
	if got := leaseLimit(p); got != 150*time.Second {
		t.Fatalf("leaseLimit = %v, want 150s", got)
	}
}
