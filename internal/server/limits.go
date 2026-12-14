package server

import (
	"sync"
	"time"
)

// limiterMaxKeys bounds every limiter map, so a flood of distinct keys cannot
// grow memory without limit.
const limiterMaxKeys = 10000

// fixedWindow allows at most max events per key in each window. It is a
// defence against abuse, not a billing meter, so a fixed window is enough.
type fixedWindow struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	entries map[string]windowEntry
	now     func() time.Time
}

type windowEntry struct {
	count int
	reset time.Time
}

func newFixedWindow(max int, window time.Duration, now func() time.Time) *fixedWindow {
	return &fixedWindow{
		max:     max,
		window:  window,
		entries: map[string]windowEntry{},
		now:     now,
	}
}

// blocked reports whether the key used up its budget. It does not consume a
// slot, so callers only charge failures.
func (l *fixedWindow) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[key]
	if !ok {
		return false
	}
	if !l.now().Before(entry.reset) {
		delete(l.entries, key)
		return false
	}
	return entry.count >= l.max
}

func (l *fixedWindow) hit(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	entry, ok := l.entries[key]
	if !ok || !now.Before(entry.reset) {
		l.prune(now)
		l.entries[key] = windowEntry{count: 1, reset: now.Add(l.window)}
		return
	}
	entry.count++
	l.entries[key] = entry
}

// prune drops expired keys, then one arbitrary key when the map is still full.
func (l *fixedWindow) prune(now time.Time) {
	if len(l.entries) < limiterMaxKeys {
		return
	}
	for key, entry := range l.entries {
		if !now.Before(entry.reset) {
			delete(l.entries, key)
		}
	}
	for key := range l.entries {
		if len(l.entries) < limiterMaxKeys {
			return
		}
		delete(l.entries, key)
	}
}

// connLimiter caps concurrent WebSocket streams in total and per client IP.
type connLimiter struct {
	mu       sync.Mutex
	total    int
	byIP     map[string]int
	maxTotal int
	maxPerIP int
}

func newConnLimiter(maxTotal, maxPerIP int) *connLimiter {
	return &connLimiter{byIP: map[string]int{}, maxTotal: maxTotal, maxPerIP: maxPerIP}
}

func (c *connLimiter) acquire(ip string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.total >= c.maxTotal || c.byIP[ip] >= c.maxPerIP {
		return false
	}
	c.total++
	c.byIP[ip]++
	return true
}

func (c *connLimiter) release(ip string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.total > 0 {
		c.total--
	}
	if c.byIP[ip] <= 1 {
		delete(c.byIP, ip)
		return
	}
	c.byIP[ip]--
}
