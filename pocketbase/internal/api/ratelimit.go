package api

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/env"
)

// RateLimitExceededError is the error for a request over a route's rate
// limit, as in server/errors.ts.
func RateLimitExceededError() error {
	return &Error{http.StatusTooManyRequests, "rate_limit_exceeded", "Rate limit exceeded for this operation"}
}

// RateLimitConfig is Outline's RATE_LIMITER_* settings.
type RateLimitConfig struct {
	// Enabled is RATE_LIMITER_ENABLED (default true). Without it no request
	// is limited.
	Enabled bool

	// Requests and Window are the default allowance of every caller,
	// RATE_LIMITER_REQUESTS (default 1000) per RATE_LIMITER_DURATION_WINDOW
	// seconds (default 60).
	Requests int
	Window   time.Duration

	// Multiplier is RATE_LIMITER_MULTIPLIER (default 1), which scales the
	// allowance of the routes with their own limit.
	Multiplier float64
}

// RateLimitConfigFromEnv reads the RATE_LIMITER_* variables.
func RateLimitConfigFromEnv(getenv func(string) string) RateLimitConfig {
	cfg := RateLimitConfig{Enabled: true, Requests: 1000, Window: time.Minute, Multiplier: 1}
	if v, err := strconv.ParseBool(getenv("RATE_LIMITER_ENABLED")); err == nil {
		cfg.Enabled = v
	}
	if v, err := strconv.Atoi(getenv("RATE_LIMITER_REQUESTS")); err == nil && v > 0 {
		cfg.Requests = v
	}
	if v, err := strconv.Atoi(getenv("RATE_LIMITER_DURATION_WINDOW")); err == nil && v > 0 {
		cfg.Window = time.Duration(v) * time.Second
	}
	if v, err := strconv.ParseFloat(getenv("RATE_LIMITER_MULTIPLIER"), 64); err == nil && v > 0 && !math.IsInf(v, 0) {
		cfg.Multiplier = v
	}
	return cfg
}

// RateLimits is the configuration of the rate limits, read from the
// environment once.
var RateLimits = sync.OnceValue(func() RateLimitConfig { return RateLimitConfigFromEnv(env.Get) })

// RateLimit returns a middleware that allows each key at most requests
// requests per window, like the rateLimiter middleware of the Node server:
// the route's limit replaces the default one (DefaultRateLimit), and
// RATE_LIMITER_MULTIPLIER scales it. key identifies the caller, such as its
// user id or IP address.
//
// Counts are kept in memory, so each server process limits on its own.
func RateLimit(requests int, window time.Duration, key func(e *core.RequestEvent) string) *hook.Handler[*core.RequestEvent] {
	return routeRateLimit(RateLimits(), requests, window, key)
}

func routeRateLimit(cfg RateLimitConfig, requests int, window time.Duration, key func(e *core.RequestEvent) string) *hook.Handler[*core.RequestEvent] {
	// Capped before the conversion to int, which a large multiplier would
	// overflow.
	scaled := min(math.Round(float64(requests)*cfg.Multiplier), math.MaxInt32)
	l := newLimiter(max(1, int(scaled)), window)
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineRateLimit",
		Func: func(e *core.RequestEvent) error {
			if !cfg.Enabled {
				return e.Next()
			}

			// From now on the default limit leaves the route's requests
			// alone. The first request was charged against it already, as
			// in Node, where a route's limiter is made on its first request.
			routeLimits.Store(e.Request.Pattern, true)
			if err := l.consume(e, key(e)); err != nil {
				return err
			}
			return e.Next()
		},
	}
}

// routeLimits holds the route patterns that have their own limit.
var routeLimits sync.Map

// DefaultRateLimitPriority runs the default limit inside the error envelope
// of the API routes, so that its error is in Outline's format, and after
// PocketBase's panic recovery and security headers, so that a refusal gets
// them as any other response does.
const DefaultRateLimitPriority = apis.DefaultRateLimitMiddlewarePriority + 1

// DefaultRateLimit returns the middleware that limits every request, as the
// defaultRateLimiter middleware of the Node server, to cfg.Requests per
// cfg.Window, except on the routes that have their own limit (RateLimit).
// Bind it to the router once. identify returns the keys a request counts
// against, in order: the request is refused once one of them is out of
// allowance, and the later ones are not charged.
func DefaultRateLimit(cfg RateLimitConfig, identify func(e *core.RequestEvent) []string) *hook.Handler[*core.RequestEvent] {
	l := newLimiter(cfg.Requests, cfg.Window)
	return &hook.Handler[*core.RequestEvent]{
		Id:       "outlineDefaultRateLimit",
		Priority: DefaultRateLimitPriority,
		Func: func(e *core.RequestEvent) error {
			if !cfg.Enabled {
				return e.Next()
			}
			if _, ok := routeLimits.Load(e.Request.Pattern); ok {
				return e.Next()
			}
			for _, key := range identify(e) {
				if err := l.consume(e, key); err != nil {
					return err
				}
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
	now       func() time.Time
}

func newLimiter(requests int, window time.Duration) *limiter {
	return &limiter{requests: requests, window: window, hits: map[string]*hits{}, now: time.Now}
}

// consume charges a request to key, or refuses it with the headers of the
// Node middleware when key is out of allowance.
func (l *limiter) consume(e *core.RequestEvent, key string) error {
	wait, ok := l.allow(key, l.now())
	if ok {
		return nil
	}

	// Whole seconds, rounded up, so that a client that waits this long is
	// not refused again.
	seconds := strconv.Itoa(int(math.Ceil(wait.Seconds())))
	h := e.Response.Header()
	h.Set("Retry-After", seconds)
	h.Set("RateLimit-Limit", strconv.Itoa(l.requests))
	h.Set("RateLimit-Remaining", "0")
	h.Set("RateLimit-Reset", seconds)
	return &rateLimitExceeded{RateLimitExceededError().(*Error)}
}

// rateLimitExceeded is RateLimitExceededError for a limit that also covers
// routes without the API envelope, such as web pages, sign-in redirects and
// PocketBase's own routes. PocketBase's error handler writes the error there
// and reads only its own errors, so the refusal carries one of those too:
// otherwise it would be answered with a 400.
type rateLimitExceeded struct {
	err *Error
}

func (e *rateLimitExceeded) Error() string { return e.err.Message }

func (e *rateLimitExceeded) Unwrap() []error {
	return []error{e.err, router.NewTooManyRequestsError(e.err.Message, nil)}
}

// allow charges a request to key at now, or reports how long until key has
// allowance again.
func (l *limiter) allow(key string, now time.Time) (wait time.Duration, ok bool) {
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

	h, found := l.hits[key]
	if !found || now.Sub(h.start) >= l.window {
		h = &hits{start: now}
		l.hits[key] = h
	}
	if h.count >= l.requests {
		return h.start.Add(l.window).Sub(now), false
	}
	h.count++
	return 0, true
}
