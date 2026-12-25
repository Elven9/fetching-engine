package scheduler

import (
	"math"
	"time"
)

// tokenEps absorbs float rounding so a timer set for the next token always finds it.
const tokenEps = 1e-9

// bucket is the token bucket of one pacing key. It starts full; a token taken is never returned.
type bucket struct {
	rate   float64 // tokens per second; <= 0 means no rate limit
	burst  float64
	tokens float64
	last   time.Time
}

func newBucket(rate float64, burst int, now time.Time) bucket {
	b := float64(max(burst, 1))
	return bucket{rate: rate, burst: b, tokens: b, last: now}
}

func (b *bucket) refill(now time.Time) {
	if b.rate <= 0 {
		b.tokens = b.burst
		return
	}
	if el := now.Sub(b.last); el > 0 {
		b.tokens = min(b.burst, b.tokens+el.Seconds()*b.rate)
		b.last = now
	}
}

// available reports whether a token can be taken at now.
func (b *bucket) available(now time.Time) bool {
	b.refill(now)
	return b.tokens >= 1-tokenEps
}

// take uses up one token. It reports false when none is available.
func (b *bucket) take(now time.Time) bool {
	if !b.available(now) {
		return false
	}
	b.tokens = max(0, b.tokens-1)
	return true
}

// wait is the time until the next token; 0 when one is available now.
func (b *bucket) wait(now time.Time) time.Duration {
	if b.available(now) {
		return 0
	}
	need := (1 - b.tokens) / b.rate
	return time.Duration(math.Ceil(need * float64(time.Second)))
}

// full reports whether the bucket has refilled to its burst.
func (b *bucket) full(now time.Time) bool {
	b.refill(now)
	return b.tokens >= b.burst-tokenEps
}

// pool is the capacity of one cost class, in weight units.
type pool struct {
	capacity int
	used     int
}

func newPool(capacity int) pool { return pool{capacity: max(capacity, 1)} }

func (p *pool) fits(w int) bool { return p.used+w <= p.capacity }
func (p *pool) acquire(w int)   { p.used += w }
func (p *pool) release(w int)   { p.used = max(0, p.used-w) }
