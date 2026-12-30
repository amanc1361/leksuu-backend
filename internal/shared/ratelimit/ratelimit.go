// Package ratelimit is a small in-memory token-bucket limiter for abuse-prone
// endpoints (login, register, refresh, password change). It is per-process:
// with multiple backend instances the effective limit multiplies by the
// instance count. Swap the Limiter implementation for a shared store
// (e.g. Redis) if the deployment scales out.
package ratelimit

import (
	"sync"
	"time"
)

// Limiter decides whether one attempt for key may proceed. When it may not,
// retryAfter is how long the caller should wait.
type Limiter interface {
	Allow(key string) (ok bool, retryAfter time.Duration)
}

type bucket struct {
	tokens float64
	last   time.Time
}

// TokenBucket refills at rate tokens/second up to burst.
type TokenBucket struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	rate    float64 // tokens per second
	burst   float64
	now     func() time.Time
}

// New returns a limiter allowing burst attempts at once, refilling at
// perMinute tokens per minute. E.g. New(10, 10) = 10/min with burst 10.
func New(perMinute, burst int) *TokenBucket {
	return &TokenBucket{
		buckets: map[string]*bucket{},
		rate:    float64(perMinute) / 60,
		burst:   float64(burst),
		now:     time.Now,
	}
}

func (l *TokenBucket) Allow(key string) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	// Opportunistic cleanup so the map cannot grow without bound.
	if len(l.buckets) > 10000 {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
	if wait < time.Second {
		wait = time.Second
	}
	return false, wait
}
