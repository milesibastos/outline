package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
)

var testRateLimits = RateLimitConfig{Enabled: true, Requests: 1000, Window: time.Minute, Multiplier: 1}

// rateLimitRequest runs a request to path through the handlers, and
// returns its error and response.
func rateLimitRequest(path, ip string, handlers ...*hook.Handler[*core.RequestEvent]) (error, *httptest.ResponseRecorder) {
	return rateLimitRequestTo("", path, ip, handlers...)
}

// rateLimitRequestTo is rateLimitRequest for a request that the route
// pattern serves.
func rateLimitRequestTo(pattern, path, ip string, handlers ...*hook.Handler[*core.RequestEvent]) (error, *httptest.ResponseRecorder) {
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

func byKey(keys ...string) func(*core.RequestEvent) []string {
	return func(*core.RequestEvent) []string { return keys }
}

// Ports server/middlewares/rateLimiter.test.ts. The paths that have their
// own limit are registered with the default limit they are bound with, so
// each case makes its own. The identifiers (users, credentials and
// addresses) are tested with auth.RateLimitIdentifiers.
func TestRateLimit(t *testing.T) {
	routeLimit := func(cfg RateLimitConfig, requests int, path string) func() error {
		h := routeRateLimit(cfg, requests, time.Hour, byKey("user"))
		return func() error {
			err, _ := rateLimitRequest(path, "192.168.1.1", h)
			return err
		}
	}

	t.Run("should register and enforce custom rate limiter with matching paths (no mountPath)", func(t *testing.T) {
		if n := allowed(10, routeLimit(testRateLimits, 5, "/auth/email")); n != 5 {
			t.Fatalf("allowed %d requests, want 5", n)
		}
	})
	t.Run("should register and enforce custom rate limiter with matching paths (with mountPath)", func(t *testing.T) {
		if n := allowed(10, routeLimit(testRateLimits, 5, "/api/documents.export")); n != 5 {
			t.Fatalf("allowed %d requests, want 5", n)
		}
	})
	t.Run("scales the per-route limit by RATE_LIMITER_MULTIPLIER", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Multiplier = 2
		if n := allowed(20, routeLimit(cfg, 5, "/api/scaled")); n != 10 {
			t.Fatalf("allowed %d requests, want 10", n)
		}
	})
	t.Run("rounds fractional multiplier results and never drops below 1", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Multiplier = 0.5
		if n := allowed(20, routeLimit(cfg, 3, "/api/rounds")); n != 2 {
			t.Fatalf("allowed %d requests, want 2", n)
		}
		cfg.Multiplier = 0.01
		if n := allowed(20, routeLimit(cfg, 3, "/api/floor")); n != 1 {
			t.Fatalf("allowed %d requests, want 1", n)
		}
	})
	t.Run("caps a multiplier too large for the limit", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Multiplier = 1e300
		if n := allowed(20, routeLimit(cfg, 3, "/api/huge")); n != 20 {
			t.Fatalf("allowed %d requests, want 20", n)
		}
	})

	t.Run("registers one limiter for case and trailing slash variants of a path", func(t *testing.T) {
		def := DefaultRateLimit(testRateLimits, func(*core.RequestEvent) []string { return []string{"user"} })
		route := routeRateLimit(testRateLimits, 3, time.Hour, byKey("user"))
		if err, _ := rateLimitRequest("/API/Documents.Variants/", "192.168.1.1", def, route); err != nil {
			t.Fatal(err)
		}

		// The router answers the variants elsewhere, without the route's
		// limit: the default limit charges them against the path's.
		for i, variant := range []string{"/api/documents.variants", "/API/Documents.Variants", "/api/documents.variants/"} {
			err, _ := rateLimitRequest(variant, "192.168.1.1", def)
			if limited(err) != (i == 2) {
				t.Fatalf("request %d to %s: %v", i, variant, err)
			}
		}
	})
	t.Run("consumes one bucket for case and trailing slash variants of a path", func(t *testing.T) {
		h := routeRateLimit(testRateLimits, 2, time.Hour, byKey("user"))
		for i, path := range []string{"/api/documents.list", "/API/Documents.List", "/api/documents.list/"} {
			err, _ := rateLimitRequest(path, "192.168.1.1", h)
			if limited(err) != (i == 2) {
				t.Fatalf("request %d to %s: %v", i, path, err)
			}
		}
	})
	t.Run("keeps the root path when normalizing", func(t *testing.T) {
		if got := normalizePath("/"); got != "/" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("should use default rate limiter when no custom rate limiter is registered", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Requests = 3
		h := DefaultRateLimit(cfg, func(*core.RequestEvent) []string { return []string{"192.168.1.1"} })
		n := allowed(10, func() error {
			err, _ := rateLimitRequest("/api/default", "192.168.1.1", h)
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
				err, _ := rateLimitRequest("/auth/forged", "192.168.1.1", h)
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
			cfg.Requests = 2
			def := DefaultRateLimit(cfg, func(*core.RequestEvent) []string { return []string{"user-abc"} })
			route := routeRateLimit(cfg, 2, time.Hour, byKey("user-abc"))

			// A route's limit is separate from the default one: only the
			// request that registers it uses the default allowance.
			for i := range 2 {
				if err, _ := rateLimitRequest("/api/documents.export", "127.0.0.1", def, route); err != nil {
					t.Fatalf("request %d: %v", i, err)
				}
			}
			if err, _ := rateLimitRequest("/api/other", "127.0.0.1", def); err != nil {
				t.Fatalf("the default allowance was used by the route: %v", err)
			}

			// The key holds the path, so a limit bound to two routes counts
			// each on its own.
			if err, _ := rateLimitRequest("/api/documents.import", "127.0.0.1", route); err != nil {
				t.Fatalf("the other path shared the bucket: %v", err)
			}
			if err, _ := rateLimitRequest("/api/documents.export", "127.0.0.1", def, route); !limited(err) {
				t.Fatalf("expected the request to be limited, got %v", err)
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
			if err, _ := rateLimitRequest("/auth/registers", "10.0.0.1", def, route); err != nil {
				t.Fatal(err)
			}
			if err, _ := rateLimitRequest("/auth/registers", "10.0.0.1", def, route); !limited(err) {
				t.Fatalf("expected the second request to be limited, got %v", err)
			}

			// Like Node, which makes a route's limiter on its first request,
			// that request also counted against the default allowance.
			if err, _ := rateLimitRequest("/api/elsewhere", "10.0.0.1", def); !limited(err) {
				t.Fatalf("expected the default allowance to be used, got %v", err)
			}
		})

		t.Run("reuses the identifiers the default middleware resolved", func(t *testing.T) {
			calls := 0
			def := DefaultRateLimit(testRateLimits, func(*core.RequestEvent) []string {
				calls++
				return []string{"user-abc"}
			})
			route := routeRateLimit(testRateLimits, 1, time.Hour, func(*core.RequestEvent) []string {
				t.Error("the route resolved the identifiers again")
				return nil
			})
			if err, _ := rateLimitRequest("/auth/reuses", "10.0.0.1", def, route); err != nil {
				t.Fatal(err)
			}
			if err, _ := rateLimitRequest("/auth/reuses", "10.0.0.1", def, route); !limited(err) {
				t.Fatalf("expected user-abc to be out of allowance, got %v", err)
			}
			if calls != 2 {
				t.Fatalf("resolved the identifiers %d times, want once per request", calls)
			}
		})
	})

	// In Node the default middleware charges a route's limit at the top of
	// the stack once the route's limiter exists, so a request counts even
	// when it is refused later, such as for its session or body.
	t.Run("charges a route's requests before the route's other middleware", func(t *testing.T) {
		refuse := &hook.Handler[*core.RequestEvent]{Func: func(*core.RequestEvent) error {
			return AuthenticationError("Authentication required")
		}}
		route := routeRateLimit(testRateLimits, 2, time.Hour, byKey("10.0.0.2"))
		for i := range 3 {
			err, _ := rateLimitRequest("/api/refused", "10.0.0.2", refuse, route)
			if limited(err) != (i == 2) {
				t.Fatalf("request %d: %v", i, err)
			}
		}
	})

	// As in Node, a path's limiter counts every request to the path, such
	// as POST subscriptions.delete once the GET link registered it, and
	// the default limit does not let those through uncounted.
	t.Run("charges the path's limit for requests that other routes serve", func(t *testing.T) {
		def := DefaultRateLimit(testRateLimits, func(*core.RequestEvent) []string { return []string{"10.0.0.3"} })
		route := routeRateLimit(testRateLimits, 3, time.Hour, byKey("10.0.0.3"))
		if err, _ := rateLimitRequestTo("GET /api/shared.delete", "/api/shared.delete", "10.0.0.3", def, route); err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			err, _ := rateLimitRequestTo("POST /api/shared.delete", "/api/shared.delete", "10.0.0.3", def)
			if limited(err) != (i == 2) {
				t.Fatalf("request %d: %v", i, err)
			}
		}
	})

	t.Run("shares a path's limit between the routes bound to it", func(t *testing.T) {
		def := DefaultRateLimit(testRateLimits, func(*core.RequestEvent) []string { return []string{"user"} })
		get := routeRateLimit(testRateLimits, 2, time.Hour, byKey("user"))
		post := routeRateLimit(testRateLimits, 2, time.Hour, byKey("user"))
		if err, _ := rateLimitRequest("/api/users.both", "10.0.0.4", def, get); err != nil {
			t.Fatal(err)
		}
		if err, _ := rateLimitRequest("/api/users.both", "10.0.0.4", def, post); err != nil {
			t.Fatal(err)
		}
		if err, _ := rateLimitRequest("/api/users.both", "10.0.0.4", def, post); !limited(err) {
			t.Fatalf("expected the path's limit to be used up, got %v", err)
		}
	})

	// A path of its own for each value of a wildcard would keep a limiter
	// for every path a client makes up.
	t.Run("does not register the paths of a route with wildcards", func(t *testing.T) {
		cfg := testRateLimits
		cfg.Requests = 2
		def := DefaultRateLimit(cfg, func(*core.RequestEvent) []string { return []string{"10.0.0.5"} })
		route := routeRateLimit(cfg, 1, time.Hour, byKey("10.0.0.5"))
		pattern := "PUT /oauth/register/{clientId}"
		if err, _ := rateLimitRequestTo(pattern, "/oauth/register/abc", "10.0.0.5", def, route); err != nil {
			t.Fatal(err)
		}

		// The route's limit still counts the path's requests, and so does
		// the default limit, which has no limiter for the path.
		if err, _ := rateLimitRequestTo(pattern, "/oauth/register/abc", "10.0.0.5", def, route); !limited(err) {
			t.Fatalf("expected the route's limit to be used up, got %v", err)
		}
		if err, _ := rateLimitRequest("/api/elsewhere", "10.0.0.5", def); !limited(err) {
			t.Fatalf("expected the default allowance to be used, got %v", err)
		}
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
			err, _ := rateLimitRequest("/api/off", "127.0.0.1", def, route)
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
