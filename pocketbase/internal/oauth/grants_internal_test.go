package oauth

import (
	"errors"
	"slices"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests mirror server/utils/oauth/OAuthInterface.test.ts.

// clientWith is an unsaved client with the redirect URIs.
func clientWith(t *testing.T, app core.App, uris ...string) Client {
	t.Helper()
	collection, err := app.FindCollectionByNameOrId(ClientsCollection)
	if err != nil {
		t.Fatal(err)
	}
	c := Client{core.NewRecord(collection)}
	c.Set("redirectUris", uris)
	return c
}

func TestValidRedirectURI(t *testing.T) {
	app := testutil.App(t)
	web := clientWith(t, app, "https://example.com/callback")
	for _, tc := range []struct {
		name       string
		registered []string
		uris       []string
		want       bool
	}{
		{"valid", nil, []string{"https://example.com/callback"}, true},
		{"invalid", nil, []string{"invalid_uri"}, false},
		{"fragment", nil, []string{"https://example.com/callback#fragment"}, false},
		{"plain HTTP", []string{"http://example.com/callback"}, []string{"http://example.com/callback"}, false},
		{"loopback 127.0.0.1", []string{"http://127.0.0.1:8080/callback"}, []string{"http://127.0.0.1:8080/callback"}, true},
		{"loopback localhost", []string{"http://localhost:8080/callback"}, []string{"http://localhost:8080/callback"}, true},
		{"loopback IPv6", []string{"http://[::1]:8080/callback"}, []string{"http://[::1]:8080/callback"}, true},
		{"loopback without port", []string{"http://localhost/callback"}, []string{"http://localhost/callback"}, true},
		{"loopback on any port", []string{"http://localhost/callback", "http://127.0.0.1:8080/cb"},
			[]string{"http://localhost:54321/callback", "http://127.0.0.1:43123/cb"}, true},
		{"loopback host, path and scheme count", []string{"http://localhost/callback"},
			[]string{"http://127.0.0.1:54321/callback", "http://localhost:54321/other", "https://localhost:54321/callback"}, false},
		{"non-loopback port counts", nil, []string{"https://example.com:8443/callback"}, false},
		// HTTPS is allowed for loopback, just not required.
		{"HTTPS loopback", []string{"https://localhost:8080/callback"}, []string{"https://localhost:8080/callback"}, true},
		{"loopback with fragment", []string{"http://127.0.0.1:8080/callback#fragment"}, []string{"http://127.0.0.1:8080/callback#fragment"}, false},
		{"private-use schemes", []string{"com.example.app:/oauth2redirect", "myapp://callback"},
			[]string{"com.example.app:/oauth2redirect", "myapp://callback"}, true},
		{"unregistered private-use scheme", []string{"com.example.app:/oauth2redirect"}, []string{"com.attacker.app:/oauth2redirect"}, false},
		{"private-use scheme with fragment", []string{"com.example.app:/oauth2redirect#fragment"}, []string{"com.example.app:/oauth2redirect#fragment"}, false},
	} {
		c := web
		if tc.registered != nil {
			c = clientWith(t, app, tc.registered...)
		}
		for _, uri := range tc.uris {
			if got := validRedirectURI(c.RedirectURIs(), uri); got != tc.want {
				t.Errorf("%s: validRedirectURI(%q) = %v, want %v", tc.name, uri, got, tc.want)
			}
		}
	}
}

func TestValidateScope(t *testing.T) {
	for _, scope := range [][]string{
		nil,
		{},
		{"read", "write"},
		{"/api/documents.info", "/api/documents.create", "/api/documents.update", "/api/documents.delete"},
		{"documents:read", "documents:write", "collections:read", "collections:write"},
	} {
		got, err := validateScope(scope)
		if err != nil || got == nil || !slices.Equal(got, scope) && len(scope) > 0 {
			t.Errorf("validateScope(%q) = %q, %v", scope, got, err)
		}
	}
	for _, scope := range [][]string{
		{"invalid.scope.periods"},
		{"documents:invalid"},
		{"documents::read"},
		{"read", "*"},
		{"/api/*.*"},
	} {
		var oe *Error
		if _, err := validateScope(scope); !errors.As(err, &oe) || oe.Code != "invalid_scope" {
			t.Errorf("validateScope(%q) = %v, want invalid_scope", scope, err)
		}
	}
}

func TestSaveCodeTrimsChallengeMethod(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "user@acme.test", "member")
	c, _, err := NewClient(app, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", map[string]any{
		"name": "Client", "teamId": team.Id, "createdById": user.Id, "clientType": ClientConfidential,
		"redirectUris": []string{"https://example.com/callback"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Save(c.Record); err != nil {
		t.Fatal(err)
	}
	cfg := Config{}.withDefaults()
	for method, want := range map[string]string{"S256  ": "S256", "   ": ""} {
		code, err := saveCode(app, cfg, c, user, "https://example.com/callback", []string{"read"}, "abc123", method)
		if err != nil {
			t.Fatal(err)
		}
		r, _, err := findCode(app, code)
		if err != nil || r == nil {
			t.Fatalf("findCode: %v", err)
		}
		if got := r.GetString("codeChallengeMethod"); got != want {
			t.Errorf("method %q was saved as %q, want %q", method, got, want)
		}
		if exp := r.GetDateTime("expiresAt").Time(); time.Until(exp) > cfg.CodeLifetime || time.Until(exp) < cfg.CodeLifetime-time.Minute {
			t.Errorf("expiresAt = %v", exp)
		}
	}
}
