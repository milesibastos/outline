package oauth_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// accessToken stores a grant to client for user and returns its token.
func (f *fixture) accessToken(t *testing.T, client oauth.Client, user *core.Record, expires time.Duration, scope ...string) (string, *core.Record) {
	token := "ol_at_" + security.RandomStringWithAlphabet(64, "0123456789abcdef")
	grant := testutil.Save(t, f.app, oauth.AuthenticationsCollection, map[string]any{
		"oauthClientId":        client.Id,
		"userId":               user.Id,
		"scope":                scope,
		"accessTokenHash":      security.SHA256(token),
		"refreshTokenHash":     security.SHA256(token + "refresh"),
		"accessTokenExpiresAt": types.NowDateTime().Add(expires),
	})
	return token, grant
}

func (f *fixture) bearer(t *testing.T, token string) *testutil.Client {
	c := f.as(t, f.user)
	c.Header.Set("Authorization", "Bearer "+token)
	return c
}

// The OAuth branch of server/middlewares/authentication.ts.
func TestAccessTokens(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.admin, published: true})
	token, grant := f.accessToken(t, c, f.user, time.Hour, "read")

	f.bearer(t, token).Post("/api/oauthClients.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
	for _, r := range []*core.Record{grant, c.Record} {
		fresh, _ := f.app.FindRecordById(r.Collection(), r.Id)
		if fresh.GetDateTime("lastActiveAt").IsZero() {
			t.Fatalf("%s was not marked active", r.Collection().Name)
		}
	}

	// The scope limits the routes, and a token cannot revoke grants.
	res := f.bearer(t, token).Post("/api/oauthAuthentications.delete", map[string]any{"oauthClientId": c.Id}).Expect(t, http.StatusForbidden)
	if res.JSON["message"] != "Access token does not have access to this resource" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	write, _ := f.accessToken(t, c, f.user, time.Hour, "write")
	res = f.bearer(t, write).Post("/api/oauthAuthentications.delete", map[string]any{"oauthClientId": c.Id}).Expect(t, http.StatusForbidden)
	if res.JSON["message"] != "Invalid authentication type" {
		t.Fatalf("unexpected error %v", res.JSON)
	}

	for want, call := range map[string]func() testutil.Response{
		"Invalid access token": func() testutil.Response {
			return f.bearer(t, "ol_at_unknown").Post("/api/oauthClients.info", map[string]any{"id": c.Id})
		},
		"Access token is expired": func() testutil.Response {
			expired, _ := f.accessToken(t, c, f.user, -time.Minute, "read")
			return f.bearer(t, expired).Post("/api/oauthClients.info", map[string]any{"id": c.Id})
		},
		"OAuth access token must be passed in the Authorization header": func() testutil.Response {
			cookie := f.anonymous(t)
			cookie.Header.Set("Cookie", "accessToken="+token)
			return cookie.Post("/api/oauthClients.info", map[string]any{"id": c.Id})
		},
	} {
		res := call().Expect(t, http.StatusUnauthorized)
		if res.JSON["message"] != want {
			t.Fatalf("expected %q, got %v", want, res.JSON)
		}
	}

	// Tokens of a deleted client stop working.
	f.as(t, f.admin).Post("/api/oauthClients.delete", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
	f.bearer(t, token).Post("/api/oauthClients.info", map[string]any{"id": c.Id}).Expect(t, http.StatusUnauthorized)
}

// The IsScope validator of the OAuthAuthentication model test.
func TestGrantScopeIsValidated(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.admin})
	r, err := f.app.FindCollectionByNameOrId(oauth.AuthenticationsCollection)
	if err != nil {
		t.Fatal(err)
	}
	grant := core.NewRecord(r)
	grant.Load(map[string]any{"id": "00000000-0000-4000-8000-000000000001", "oauthClientId": c.Id, "userId": f.user.Id,
		"scope": []string{"documents:read,documents:write"}})
	if err := f.app.Save(grant); err == nil || !strings.Contains(err.Error(), "Scope must be a valid API scope") {
		t.Fatalf("expected the scope to be refused, got %v", err)
	}
}
