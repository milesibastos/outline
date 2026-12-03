package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/router"
)

var testRateLimits = RateLimitConfig{Enabled: true, Requests: 1000, Window: time.Minute, Multiplier: 1}

// rateLimitRequest runs a request to path, served by the route pattern,
// through the handlers, and returns its error and response.
func rateLimitRequest(pattern, path, ip string, handlers ...*hook.Handler[*core.RequestEvent]) (error, *httptest.ResponseRecorder) {
	r := httptest.NewRequest(http.MethodPost, path, nil)
	r.Pattern = pattern
	r.RemoteAddr = ip + ":1234"
	w := httptest.NewRecorder()
	e := &core.RequestEvent{Event: router.Event{Response: w, Request: r}}
	h := &hook.Hook[*core.RequestEvent]{}
	for _, handler := range handlers {
		h.Bind(handler)
	}
	return h.Trigger(e, func(*core.RequestEvent) error { return nil }), w
}

// allowed counts the requests that pass before the first one refused, up
// to n.
func allowed(n int, run func() error) int {
	for i := range n {
		if err := run(); err != nil {
			return i
		}
	}
	return n
}

func limited(err error) bool {
	var ae *Error
	return errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests && ae.ID == "rate_limit_exceeded"
}

func byKey(key string) func(*core.RequestEvent) string {
	return func(*core.RequestEvent) string { return key }
}

// Ports server/middlewares/rateLimiter.test.ts. The routes that have their
// own limit are remembered for the process, so each case uses its own
// route patterns. The identifiers of the
// default limit (users, credentials and addresses) are tested with
// auth.RateLimitIdentifiers.
func TestRateLimit(t *testing.T) {
	// Start from no remembered routes, so that the test can run again in
	// the same process (go test -count).
	routeLimits.Clear()

	routeLimit := func(cfg RateLimitConfig, requests int, pattern string) func() error {
		h := routeRateLimit(cfg, requests, time.Hour, byKey("user"))
		return func() error {
			err, _ := rateLimitRequest(pattern, "/x", "192.168.1.1", h)
			return err
		}
	}

	t.Run("should register and enforce custom rate limiter with matching paths (no mountPath)", func(t *testing.T) {
		if n := allowed(10, routeLimit(testRateLimits, 5, "POST /auth/email")); n != 5 {
			t.Fatalf("allowed %d requests, want 5", n)
		}
	})
	t.Run("should register and enforce custom rate limiter with matching paths (with mountPath)", func(t *testing.T) {
		if n := allowed(10, routeLimit(testRateLimits, 5, "POST /api/documents.export")); n != 5 {
			t.Fatalf("allowed %d requests, want 5", n)
		}
	})
	t.Run("scales the per-route limit by RATE_LIMITER_MULTIPLIER", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Multiplier = 2
		if n := allowed(20, routeLimit(cfg, 5, "POST /api/scaled")); n != 10 {
			t.Fatalf("allowed %d requests, want 10", n)
		}
	})
	t.Run("rounds fractional multiplier results and never drops below 1", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Multiplier = 0.5
		if n := allowed(20, routeLimit(cfg, 3, "POST /api/rounds")); n != 2 {
			t.Fatalf("allowed %d requests, want 2", n)
		}
		cfg.Multiplier = 0.01
		if n := allowed(20, routeLimit(cfg, 3, "POST /api/floor")); n != 1 {
			t.Fatalf("allowed %d requests, want 1", n)
		}
	})
	t.Run("caps a multiplier too large for the limit", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Multiplier = 1e300
		if n := allowed(20, routeLimit(cfg, 3, "POST /api/huge")); n != 20 {
			t.Fatalf("allowed %d requests, want 20", n)
		}
	})

	// The router matches paths exactly, so a route's limiter is the route's
	// whatever the path: the case and trailing slash tests of Node's
	// normalizePath come down to one bucket per route.
	t.Run("consumes one bucket for case and trailing slash variants of a path", func(t *testing.T) {
		h := routeRateLimit(testRateLimits, 2, time.Hour, byKey("user"))
		for i, path := range []string{"/api/documents.list", "/API/Documents.List", "/api/documents.list/"} {
			err, _ := rateLimitRequest("POST /api/documents.list", path, "192.168.1.1", h)
			if limited(err) != (i == 2) {
				t.Fatalf("request %d to %s: %v", i, path, err)
			}
		}
	})

	t.Run("should use default rate limiter when no custom rate limiter is registered", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Requests = 3
		h := DefaultRateLimit(cfg, func(*core.RequestEvent) []string { return []string{"192.168.1.1"} })
		n := allowed(10, func() error {
			err, _ := rateLimitRequest("POST /api/default", "/api/default", "192.168.1.1", h)
			return err
		})
		if n != 3 {
			t.Fatalf("allowed %d requests, want 3", n)
		}
	})

	t.Run("cache-keyed rate limiting", func(t *testing.T) {
		t.Run("rejects when a forged credential exhausts the address bucket", func(t *testing.T) {
			cfg := testRateLimits
			cfg.Requests = 2
			var keys []string
			h := DefaultRateLimit(cfg, func(*core.RequestEvent) []string { return keys })
			run := func(k ...string) error {
				keys = k
				err, _ := rateLimitRequest("POST /auth/forged", "/auth/forged", "192.168.1.1", h)
				return err
			}

			// The address uses up its allowance, then a forged credential
			// from it is refused on the address.
			_, _ = run("192.168.1.1"), run("192.168.1.1")
			if err := run("192.168.1.1", "cred:forged"); !limited(err) {
				t.Fatalf("expected the request to be limited, got %v", err)
			}

			// The credential got no bucket: its whole allowance is left.
			if err := run("cred:forged"); err != nil {
				t.Fatalf("the refused request was charged to the credential: %v", err)
			}
			if err := run("cred:forged"); err != nil {
				t.Fatalf("the refused request was charged to the credential: %v", err)
			}
		})

		t.Run("prefixes the key with fullPath when a custom limiter is registered", func(t *testing.T) {
			cfg := testRateLimits
			cfg.Requests = 1
			def := DefaultRateLimit(cfg, func(*core.RequestEvent) []string { return []string{"user-abc"} })
			route := routeRateLimit(cfg, 5, time.Hour, byKey("user-abc"))

			// A route's limit is separate from the default one: the default
			// allowance of one request is not used up by the route's.
			for i := range 3 {
				if err, _ := rateLimitRequest("POST /api/documents.export", "/api/documents.export", "127.0.0.1", def, route); err != nil {
					t.Fatalf("request %d: %v", i, err)
				}
			}
			if err, _ := rateLimitRequest("POST /api/other", "/api/other", "127.0.0.1", def); err != nil {
				t.Fatalf("the default allowance was used by the route: %v", err)
			}
		})
	})

	t.Run("first request accounting", func(t *testing.T) {
		t.Run("charges the request that registers a route limiter", func(t *testing.T) {
			cfg := testRateLimits
			cfg.Requests = 1
			def := DefaultRateLimit(cfg, func(*core.RequestEvent) []string { return []string{"10.0.0.1"} })
			route := routeRateLimit(cfg, 1, time.Hour, byKey("10.0.0.1"))

			// The first request is charged against the route's limit, and
			// the next one refused.
			if err, _ := rateLimitRequest("POST /auth/registers", "/auth/registers", "10.0.0.1", def, route); err != nil {
				t.Fatal(err)
			}
			if err, _ := rateLimitRequest("POST /auth/registers", "/auth/registers", "10.0.0.1", def, route); !limited(err) {
				t.Fatalf("expected the second request to be limited, got %v", err)
			}

			// Like Node, which makes a route's limiter on its first request,
			// that request also counted against the default allowance.
			if err, _ := rateLimitRequest("POST /api/elsewhere", "/api/elsewhere", "10.0.0.1", def); !limited(err) {
				t.Fatalf("expected the default allowance to be used, got %v", err)
			}
		})
	})

	t.Run("rejection headers", func(t *testing.T) {
		// tripLimiter refuses a request msBeforeNext before the window ends
		// and returns the headers written.
		tripLimiter := func(msBeforeNext int) http.Header {
			l := newLimiter(5, time.Hour)
			start := time.Now()
			l.now = func() time.Time { return start }
			for range 5 {
				l.allow("user", start)
			}
			l.now = func() time.Time { return start.Add(time.Hour - time.Duration(msBeforeNext)*time.Millisecond) }
			r := httptest.NewRequest(http.MethodPost, "/auth/quota", nil)
			w := httptest.NewRecorder()
			if err := l.consume(&core.RequestEvent{Event: router.Event{Response: w, Request: r}}, "user"); !limited(err) {
				t.Fatalf("expected the request to be limited, got %v", err)
			}
			return w.Header()
		}
		expect := func(t *testing.T, h http.Header, name, want string) {
			t.Helper()
			if got := h.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		t.Run("reports the wait as a whole number of seconds", func(t *testing.T) {
			h := tripLimiter(59986)
			expect(t, h, "Retry-After", "60")
			expect(t, h, "RateLimit-Reset", "60")
		})
		t.Run("rounds up so a client that waits is not rejected again", func(t *testing.T) {
			h := tripLimiter(1)
			expect(t, h, "Retry-After", "1")
			expect(t, h, "RateLimit-Reset", "1")
		})
		t.Run("reports the limit and the remaining quota", func(t *testing.T) {
			h := tripLimiter(30000)
			expect(t, h, "RateLimit-Limit", "5")
			expect(t, h, "RateLimit-Remaining", "0")
		})
	})

	t.Run("refuses with a 429 on routes without the API envelope", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Requests = 1
		r := router.NewRouter(func(w http.ResponseWriter, req *http.Request) (*core.RequestEvent, router.EventCleanupFunc) {
			return &core.RequestEvent{Event: router.Event{Response: w, Request: req}}, nil
		})
		r.Bind(DefaultRateLimit(cfg, func(*core.RequestEvent) []string { return []string{"ip"} }))
		r.GET("/page", func(e *core.RequestEvent) error { return e.String(http.StatusOK, "ok") })
		mux, err := r.BuildMux()
		if err != nil {
			t.Fatal(err)
		}
		var w *httptest.ResponseRecorder
		for range 2 {
			w = httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/page", nil))
		}
		if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
			t.Fatalf("got %d %s", w.Code, w.Body)
		}
	})

	t.Run("is off without RATE_LIMITER_ENABLED", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Enabled, cfg.Requests = false, 1
		def := DefaultRateLimit(cfg, func(*core.RequestEvent) []string { return []string{"ip"} })
		route := routeRateLimit(cfg, 1, time.Hour, byKey("ip"))
		n := allowed(5, func() error {
			err, _ := rateLimitRequest("POST /api/off", "/api/off", "127.0.0.1", def, route)
			return err
		})
		if n != 5 {
			t.Fatalf("allowed %d requests, want 5", n)
		}
	})
}

func TestRateLimitConfigFromEnv(t *testing.T) {
	env := map[string]string{}
	getenv := func(name string) string { return env[name] }
	if cfg := RateLimitConfigFromEnv(getenv); cfg != testRateLimits {
		t.Fatalf("defaults %+v", cfg)
	}
	env = map[string]string{"RATE_LIMITER_ENABLED": "false", "RATE_LIMITER_REQUESTS": "50", "RATE_LIMITER_DURATION_WINDOW": "10", "RATE_LIMITER_MULTIPLIER": "1.5"}
	want := RateLimitConfig{Enabled: false, Requests: 50, Window: 10 * time.Second, Multiplier: 1.5}
	if cfg := RateLimitConfigFromEnv(getenv); cfg != want {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
	env = map[string]string{"RATE_LIMITER_MULTIPLIER": "Inf"}
	if cfg := RateLimitConfigFromEnv(getenv); cfg.Multiplier != 1 {
		t.Fatalf("an infinite multiplier was kept: %+v", cfg)
	}
}
