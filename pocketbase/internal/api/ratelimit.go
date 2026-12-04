package api

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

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

// RateLimit returns a middleware that allows each caller at most requests
// requests per window on the route's path, like the rateLimiter middleware
// of the Node server: the route's limit replaces the default one
// (DefaultRateLimit), and RATE_LIMITER_MULTIPLIER scales it. identify
// returns the keys a request counts against, as for DefaultRateLimit
// (auth.RateLimitIdentifiers); the keys DefaultRateLimit resolved for the
// request are reused.
//
// It runs where DefaultRateLimit does, before the route's other middleware
// (session, CSRF) and the handler's validation, whatever order it is bound
// in: in Node a route's limiter, once made, is charged by the default
// middleware at the top of the stack, so a request that fails to sign in
// or to validate still counts.
//
// The first request to a path registers the route's limiter with
// DefaultRateLimit, which from then on charges every request to the path
// against it, whatever route serves it: another method, or a case or
// trailing slash variant that the router answers elsewhere. A route that
// serves many paths (with wildcards, or a pattern ending in a slash) is not
// registered, so that the paths it serves do not each keep a limiter for
// good; its requests count against the default limit too.
// Without DefaultRateLimit, the route's limiter counts its own requests.
//
// Counts are kept in memory, so each server process limits on its own.
func RateLimit(requests int, window time.Duration, identify func(e *core.RequestEvent) []string) *hook.Handler[*core.RequestEvent] {
	return routeRateLimit(RateLimits(), requests, window, identify)
}

func routeRateLimit(cfg RateLimitConfig, requests int, window time.Duration, identify func(e *core.RequestEvent) []string) *hook.Handler[*core.RequestEvent] {
	// Capped before the conversion to int, which a large multiplier would
	// overflow.
	scaled := min(math.Round(float64(requests)*cfg.Multiplier), math.MaxInt32)
	l := newLimiter(max(1, int(scaled)), window)
	return &hook.Handler[*core.RequestEvent]{
		Id:       "outlineRateLimit",
		Priority: DefaultRateLimitPriority,
		Func: func(e *core.RequestEvent) error {
			if !cfg.Enabled {
				return e.Next()
			}
			path := normalizePath(e.Request.URL.Path)
			state, _ := e.Get(rateLimitStateKey).(*rateLimitState)
			if state == nil {
				if err := l.consumeAll(e, path+":", identify(e)); err != nil {
					return err
				}
				return e.Next()
			}

			// The default limit charged the path's limiter already.
			if state.charged {
				return e.Next()
			}

			// The path's first request registers its limiter, and is
			// charged against it here, after the default limit, as in Node,
			// where a route's limiter is made on its first request.
			lim := l
			if pattern := e.Request.Pattern; !strings.Contains(pattern, "{") && !strings.HasSuffix(pattern, "/") {
				registered, _ := state.paths.LoadOrStore(path, l)
				lim = registered.(*limiter)
			}
			if err := lim.consumeAll(e, path+":", state.ids); err != nil {
				return err
			}
			return e.Next()
		},
	}
}

// rateLimitStateKey stores a request's rateLimitState on its event.
const rateLimitStateKey = "outlineRateLimitState"

// rateLimitState is what DefaultRateLimit leaves on a request for the
// route's own limit.
type rateLimitState struct {
	// ids are the keys DefaultRateLimit resolved for the request
	// (ctx.state.rateLimiterIdentifiers).
	ids []string

	// paths holds the limiter of each normalized path that has its own
	// limit (RateLimiter.rateLimiterMap).
	paths *sync.Map

	// charged is set when DefaultRateLimit charged the request against its
	// path's limiter.
	charged bool
}

// normalizePath is RateLimiter.normalizePath: the path without case or a
// trailing slash, as the Node router matches it, so that its variants share
// a limiter.
func normalizePath(path string) string {
	path = strings.ToLower(path)
	if len(path) > 1 {
		return strings.TrimSuffix(path, "/")
	}
	return path
}

// DefaultRateLimitPriority runs the default limit inside the error envelope
// of the API routes, so that its error is in Outline's format, and after
// PocketBase's panic recovery and security headers, so that a refusal gets
// them as any other response does. The routes' own limits run there too.
const DefaultRateLimitPriority = apis.DefaultRateLimitMiddlewarePriority + 1

// DefaultRateLimit returns the middleware that limits every request, as the
// defaultRateLimiter middleware of the Node server, to cfg.Requests per
// cfg.Window, except on the paths that have their own limit (RateLimit),
// whose requests it charges against that limit instead. Bind it to the
// router once. identify returns the keys a request counts against, in
// order: the request is refused once one of them is out of allowance, and
// the later ones are not charged.
func DefaultRateLimit(cfg RateLimitConfig, identify func(e *core.RequestEvent) []string) *hook.Handler[*core.RequestEvent] {
	l := newLimiter(cfg.Requests, cfg.Window)
	paths := &sync.Map{}
	return &hook.Handler[*core.RequestEvent]{
		Id:       "outlineDefaultRateLimit",
		Priority: DefaultRateLimitPriority,
		Func: func(e *core.RequestEvent) error {
			if !cfg.Enabled {
				return e.Next()
			}
			state := &rateLimitState{ids: identify(e), paths: paths}
			e.Set(rateLimitStateKey, state)
			path := normalizePath(e.Request.URL.Path)
			if registered, ok := paths.Load(path); ok {
				state.charged = true
				if err := registered.(*limiter).consumeAll(e, path+":", state.ids); err != nil {
					return err
				}
				return e.Next()
			}
			if err := l.consumeAll(e, "", state.ids); err != nil {
				return err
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

// consumeAll charges a request to each key in turn, after prefix, and
// stops at the first one out of allowance.
func (l *limiter) consumeAll(e *core.RequestEvent, prefix string, keys []string) error {
	for _, key := range keys {
		if err := l.consume(e, prefix+key); err != nil {
			return err
		}
	}
	return nil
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
