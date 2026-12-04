package auth_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports the "cache-keyed rate limiting" cases of
// server/middlewares/rateLimiter.test.ts: the keys a request counts against
// in the default rate limit.
func TestRateLimitIdentifiers(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "user@example.com", "member")
	identify := auth.RateLimitIdentifiers(auth.Config{})
	keys := func(ip, token string) []string {
		r := httptest.NewRequest(http.MethodPost, "/api/documents.list", nil)
		r.RemoteAddr = ip + ":1234"
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return identify(&core.RequestEvent{App: app, Event: router.Event{Response: httptest.NewRecorder(), Request: r}})
	}
	expect := func(t *testing.T, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("keys %v, want %v", got, want)
		}
	}
	apiKey := func(c string) string { return auth.APIKeyPrefix + strings.Repeat(c, 38) }

	t.Run("falls back to IP when no token is present", func(t *testing.T) {
		expect(t, keys("192.168.1.1", ""), "192.168.1.1")
	})
	t.Run("keys API key tokens by credential and address, without Redis or JWT verify", func(t *testing.T) {
		token := apiKey("a")
		expect(t, keys("192.168.1.1", token), "192.168.1.1", auth.CredentialRateLimitKey(token))
		token = auth.OAuthAccessTokenPrefix + "token"
		expect(t, keys("192.168.1.1", token), "192.168.1.1", auth.CredentialRateLimitKey(token))
	})
	t.Run("shares one credential bucket across many addresses", func(t *testing.T) {
		token := apiKey("b")
		expect(t, keys("34.96.44.38", token), "34.96.44.38", auth.CredentialRateLimitKey(token))
		expect(t, keys("136.124.35.177", token), "136.124.35.177", auth.CredentialRateLimitKey(token))
	})
	t.Run("gives distinct credentials distinct buckets", func(t *testing.T) {
		if auth.CredentialRateLimitKey(apiKey("c")) == auth.CredentialRateLimitKey(apiKey("d")) {
			t.Fatal("two credentials share a key")
		}
	})
	t.Run("does not expose the credential in the identifier", func(t *testing.T) {
		if token := apiKey("e"); strings.Contains(auth.CredentialRateLimitKey(token), token) {
			t.Fatal("the key holds the credential")
		}
	})
	t.Run("still consumes the address bucket for an unverifiable credential", func(t *testing.T) {
		// Forged tokens that look like API keys but do not exist.
		for _, token := range []string{strings.Repeat("f", 38), strings.Repeat("g", 38)} {
			expect(t, keys("192.168.1.1", token), "192.168.1.1", auth.CredentialRateLimitKey(token))
		}
	})
	t.Run("falls back to IP when token fails verification (forged or expired)", func(t *testing.T) {
		expect(t, keys("192.168.1.1", "forged-or-unknown-token"), "192.168.1.1")
	})
	t.Run("verifies and caches the user on cache miss, then keys by user", func(t *testing.T) {
		token := testutil.Session(t, app, user)
		expect(t, keys("192.168.1.1", token), user.Id)
		expect(t, keys("10.0.0.1", token), user.Id)
	})
	t.Run("keys on user id when token is in cache without re-verifying", func(t *testing.T) {
		token := testutil.Session(t, app, user)
		expect(t, keys("192.168.1.1", token), user.Id)

		// The token no longer verifies, but its user is remembered.
		testutil.Set(t, app, user, "deletedAt", "2026-01-01 00:00:00.000Z")
		expect(t, keys("192.168.1.1", token), user.Id)
		if _, err := auth.UserForToken(app, auth.Config{}, token, ""); err == nil {
			t.Fatal("expected the token not to verify any more")
		}
	})
	t.Run("keys by user on any host when cloud hosted, as getUserForJWT", func(t *testing.T) {
		// The session cookie reaches the base domain's host too, where the
		// workspace's session is refused.
		cloud := auth.RateLimitIdentifiers(auth.Config{CloudHosted: true, URL: "https://outline.example.com"})
		other := testutil.User(t, app, team, "cloud@example.com", "member")
		token := testutil.Session(t, app, other)
		r := httptest.NewRequest(http.MethodPost, "https://outline.example.com/api/documents.list", nil)
		r.RemoteAddr = "192.168.1.1:1234"
		r.Header.Set("Authorization", "Bearer "+token)
		expect(t, cloud(&core.RequestEvent{App: app, Event: router.Event{Response: httptest.NewRecorder(), Request: r}}), other.Id)
	})
}

// Ports the clearCachedToken call of auth.delete: a signed out token no
// longer counts against its user.
func TestRateLimitIdentifiersForgetSignedOutToken(t *testing.T) {
	e := setup(t, auth.Config{})
	team := testutil.Team(t, e.app, "Acme")
	user := testutil.User(t, e.app, team, "user@example.com", "member")
	token := testutil.Session(t, e.app, user)
	identify := auth.RateLimitIdentifiers(auth.Config{})
	keys := func() []string {
		r := httptest.NewRequest(http.MethodPost, "/api/documents.list", nil)
		r.RemoteAddr = "192.168.1.1:1234"
		r.Header.Set("Authorization", "Bearer "+token)
		return identify(&core.RequestEvent{App: e.app, Event: router.Event{Response: httptest.NewRecorder(), Request: r}})
	}

	if got := keys(); !slices.Equal(got, []string{user.Id}) {
		t.Fatalf("keys %v before sign-out", got)
	}
	if status, data := e.call(token, "/api/auth.delete", "{}"); status != http.StatusOK {
		t.Fatalf("auth.delete: %d %v", status, data)
	}
	if got := keys(); !slices.Equal(got, []string{"192.168.1.1"}) {
		t.Fatalf("keys %v after sign-out", got)
	}
}
