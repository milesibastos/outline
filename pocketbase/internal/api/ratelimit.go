package api

import (
	"net/http"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
)

// RateLimitExceededError is the error for a request over a route's rate
// limit, as in server/errors.ts.
func RateLimitExceededError() error {
	return &Error{http.StatusTooManyRequests, "rate_limit_exceeded", "Rate limit exceeded for this operation"}
}

// RateLimit returns a middleware that allows each key at most requests
// requests per window, like the rateLimiter middleware of the Node server.
// key identifies the caller, such as its user id or IP address.
//
// Counts are kept in memory, so each server process limits on its own.
func RateLimit(requests int, window time.Duration, key func(e *core.RequestEvent) string) *hook.Handler[*core.RequestEvent] {
	l := &limiter{requests: requests, window: window, hits: map[string]*hits{}}
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineRateLimit",
		Func: func(e *core.RequestEvent) error {
			if !l.allow(key(e), time.Now()) {
				return RateLimitExceededError()
			}
			return e.Next()
		},
	}
}

type hits struct {
	start time.Time
	count int
}

// limiter counts requests per key in fixed windows.
type limiter struct {
	mu        sync.Mutex
	requests  int
	window    time.Duration
	hits      map[string]*hits
	lastSweep time.Time
}

func (l *limiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	// Forget finished windows now and then, so the map stays small.
	if now.Sub(l.lastSweep) >= l.window {
		for k, h := range l.hits {
			if now.Sub(h.start) >= l.window {
				delete(l.hits, k)
			}
		}
		l.lastSweep = now
	}

	h, ok := l.hits[key]
	if !ok || now.Sub(h.start) >= l.window {
		h = &hits{start: now}
		l.hits[key] = h
	}
	if h.count >= l.requests {
		return false
	}
	h.count++
	return true
}
