// Package ratelimit provides small in-memory fixed-window rate limiters for
// the public device-pairing endpoints. A single instance serves this
// deployment, so process memory is sufficient.
package ratelimit

import (
	"sync"
	"time"
)

type window struct {
	count int
	reset time.Time
}

// Limiter counts events per key over a fixed window.
type Limiter struct {
	mu      sync.Mutex
	windows map[string]*window
}

// New returns an empty limiter.
func New() *Limiter { return &Limiter{windows: map[string]*window{}} }

// Allow reports whether an event for key may proceed under limit events per
// window duration, and records it when allowed.
func (l *Limiter) Allow(key string, limit int, dur time.Duration) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = map[string]*window{}
	}
	w, ok := l.windows[key]
	if !ok || now.After(w.reset) {
		l.windows[key] = &window{count: 1, reset: now.Add(dur)}
		return true
	}
	if w.count >= limit {
		return false
	}
	w.count++
	return true
}
