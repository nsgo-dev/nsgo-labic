package server

import (
	"math"
	"sync"
	"time"
)

// rateLimiter is a bounded token bucket set. A key that is unknown and cannot
// replace an idle bucket is rejected, so the map never grows without a limit.
type rateLimiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	maxKeys int
	now     func() time.Time
	buckets map[string]*tokenBucket
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(perMinute, burst, maxKeys int) *rateLimiter {
	if perMinute <= 0 {
		perMinute = 1
	}
	if burst <= 0 {
		burst = 1
	}
	if maxKeys <= 0 {
		maxKeys = 1
	}
	return &rateLimiter{
		rate:    float64(perMinute) / 60,
		burst:   float64(burst),
		maxKeys: maxKeys,
		now:     time.Now,
		buckets: map[string]*tokenBucket{},
	}
}

// allow spends one token for the key. The second result is the wait before a
// retry can succeed, rounded up to whole seconds.
func (l *rateLimiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	bucket, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.maxKeys && !l.evictIdle(now) {
			return false, time.Minute
		}
		bucket = &tokenBucket{tokens: l.burst, last: now}
		l.buckets[key] = bucket
	}
	elapsed := now.Sub(bucket.last).Seconds()
	if elapsed > 0 {
		bucket.tokens = math.Min(l.burst, bucket.tokens+elapsed*l.rate)
		bucket.last = now
	}
	if bucket.tokens < 1 {
		wait := (1 - bucket.tokens) / l.rate
		return false, time.Duration(math.Ceil(wait)) * time.Second
	}
	bucket.tokens--
	return true, 0
}

// evictIdle drops full buckets that have been silent for a minute. The caller
// holds the lock.
func (l *rateLimiter) evictIdle(now time.Time) bool {
	freed := false
	for key, bucket := range l.buckets {
		elapsed := now.Sub(bucket.last)
		if elapsed >= time.Minute && bucket.tokens+elapsed.Seconds()*l.rate >= l.burst {
			delete(l.buckets, key)
			freed = true
		}
	}
	return freed
}
