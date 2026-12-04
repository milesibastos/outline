package oauth_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests mirror server/routes/oauth/index.test.ts and the parts of
// server/routes/oauth/oauth.test.ts that do not need client ID metadata
// documents.

// cloud is a cloud hosted deployment, where workspaces live on subdomains
// of outline.dev, as in the Node tests.
var cloud = auth.Config{URL: "https://app.outline.dev", CloudHosted: true}

// request is an HTTP request to the OAuth routes.
type request struct {
	method, path string
	form         url.Values
	json         any
	header       map[string]string
}

func (f *fixture) do(t *testing.T, r request) testutil.Response {
	t.Helper()
	var body io.Reader = http.NoBody
	contentType := ""
	switch {
	case r.form != nil:
		body, contentType = strings.NewReader(r.form.Encode()), "application/x-www-form-urlencoded"
	case r.json != nil:
		raw, _ := json.Marshal(r.json)
		body, contentType = bytes.NewReader(raw), "application/json"
	}
	method := r.method
	if method == "" {
		method = http.MethodPost
	}
	req := httptest.NewRequest(method, r.path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range r.header {
		if strings.EqualFold(k, "host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	res := testutil.Response{ResponseRecorder: rec}
	_ = json.Unmarshal(rec.Body.Bytes(), &res.JSON)
	return res
}

// expectOAuthError checks an RFC 6749 error response.
func expectOAuthError(t *testing.T, res testutil.Response, status int, code, description string) {
	t.Helper()
	res.Expect(t, status)
	if code != "" && res.JSON["error"] != code {
		t.Fatalf("error = %v, want %s: %s", res.JSON["error"], code, res.Body.String())
	}
	if d, _ := res.JSON["error_description"].(string); !strings.Contains(d, description) {
		t.Fatalf("error_description = %q, want it to contain %q", d, description)
	}
}

func randomHex() string { return security.RandomStringWithAlphabet(64, "0123456789abcdef") }

// grant is an issued access and refresh token pair.
type grant struct {
	record                *core.Record
	access, refresh, grID string
}

// grant creates an authentication with known tokens, as
// buildOAuthAuthentication does.
func (f *fixture) grant(t *testing.T, client oauth.Client, user *core.Record, grantID string, scope ...string) grant {
	t.Helper()
	g := grant{access: auth.OAuthAccessTokenPrefix + randomHex(), refresh: oauth.RefreshTokenPrefix + randomHex(), grID: grantID}
	if g.grID == "" {
		g.grID = uuid.NewString()
	}
	g.record = testutil.Save(t, f.app, oauth.AuthenticationsCollection, map[string]any{
		"oauthClientId":         client.Id,
		"userId":                user.Id,
		"scope":                 scope,
		"accessTokenHash":       security.SHA256(g.access),
		"refreshTokenHash":      security.SHA256(g.refresh),
		"accessTokenExpiresAt":  types.NowDateTime().Add(time.Hour),
		"refreshTokenExpiresAt": types.NowDateTime().Add(24 * time.Hour),
		"grantId":               g.grID,
	})
	return g
}

type codeOpts struct {
	client    oauth.Client
	user      *core.Record
	grantID   string
	challenge string
}

// code creates an authorization code, as buildOAuthAuthorizationCode does,
// and returns it.
func (f *fixture) code(t *testing.T, o codeOpts) string {
	t.Helper()
	code := oauth.CodePrefix + randomHex()
	data := map[string]any{
		"authorizationCodeHash": security.SHA256(code),
		"expiresAt":             types.NowDateTime().Add(10 * time.Second),
		"scope":                 []string{"read"},
		"redirectUri":           o.client.RedirectURIs()[0],
		"oauthClientId":         o.client.Id,
		"userId":                o.user.Id,
		"grantId":               o.grantID,
	}
	if o.challenge != "" {
		data["codeChallenge"] = o.challenge
		data["codeChallengeMethod"] = "S256"
	}
	testutil.Save(t, f.app, oauth.CodesCollection, data)
	return code
}

// publicClient is a client without a secret, as public MCP clients are.
func (f *fixture) publicClient(t *testing.T) oauth.Client {
	t.Helper()
	c := f.client(t, clientOpts{team: f.team, creator: f.admin})
	c.Set("clientType", oauth.ClientPublic)
	if err := f.app.Save(c.Record); err != nil {
		t.Fatal(err)
	}
	return c
}

// live counts the live authentications matching where.
func (f *fixture) live(t *testing.T, where dbx.HashExp) int {
	t.Helper()
	where["deletedAt"] = ""
	var n int
	err := f.app.DB().Select("count(*)").From(oauth.AuthenticationsCollection).Where(where).Row(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRevoke(t *testing.T) {
	f := setup(t)
	client := f.client(t, clientOpts{team: f.team, creator: f.admin})

	for name, token := range map[string]func(g grant) string{
		"access token":  func(g grant) string { return g.access },
		"refresh token": func(g grant) string { return g.refresh },
	} {
		t.Run(name, func(t *testing.T) {
			g := f.grant(t, client, f.user, "", "read")
			res := f.do(t, request{path: "/oauth/revoke", json: map[string]any{"token": token(g)}}).Expect(t, http.StatusOK)
			if res.JSON["success"] != true {
				t.Fatalf("unexpected body %v", res.JSON)
			}
			if f.live(t, dbx.HashExp{"id": g.record.Id}) != 0 {
				t.Fatal("the authentication was not revoked")
			}
		})
	}
	if n := f.published.count("oauthAuthentications.delete"); n != 2 {
		t.Fatalf("published %d delete events, want 2", n)
	}

	t.Run("invalid token", func(t *testing.T) {
		f.do(t, request{path: "/oauth/revoke", json: map[string]any{"token": "invalid-token"}}).Expect(t, http.StatusOK)
	})
	t.Run("missing token", func(t *testing.T) {
		expectOAuthError(t, f.do(t, request{path: "/oauth/revoke", json: map[string]any{}}), http.StatusBadRequest, "invalid_request", "token: Required")
	})
}

// tokenRequest posts a form to the token endpoint.
func (f *fixture) token(t *testing.T, form map[string]string) testutil.Response {
	t.Helper()
	values := url.Values{}
	for k, v := range form {
		if v != "" {
			values.Set(k, v)
		}
	}
	return f.do(t, request{path: "/oauth/token", form: values})
}

func expectTokens(t *testing.T, res testutil.Response) {
	t.Helper()
	res.Expect(t, http.StatusOK)
	access, _ := res.JSON["access_token"].(string)
	refresh, _ := res.JSON["refresh_token"].(string)
	expires, _ := res.JSON["expires_in"].(float64)
	if !strings.HasPrefix(access, "ol_at_") || !strings.HasPrefix(refresh, "ol_rt_") || res.JSON["token_type"] != "Bearer" || expires <= 0 {
		t.Fatalf("unexpected body %v", res.JSON)
	}
	if res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", res.Header().Get("Cache-Control"))
	}
}

func TestRefreshTokenGrant(t *testing.T) {
	f := setup(t)
	confidential := f.client(t, clientOpts{team: f.team, creator: f.admin})
	public := f.publicClient(t)

	t.Run("confidential client with client_secret", func(t *testing.T) {
		g := f.grant(t, confidential, f.user, "", "read")
		res := f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh,
			"client_id": confidential.ClientID(), "client_secret": f.secret(t, confidential)})
		expectTokens(t, res)
		if res.JSON["scope"] != "read" {
			t.Fatalf("scope = %v", res.JSON["scope"])
		}
		// The new pair belongs to the same grant, and the old one is revoked.
		if f.live(t, dbx.HashExp{"grantId": g.grID}) != 1 || f.live(t, dbx.HashExp{"id": g.record.Id}) != 0 {
			t.Fatal("the refresh token was not rotated within its grant")
		}
	})

	t.Run("public client without client_secret", func(t *testing.T) {
		g := f.grant(t, public, f.user, "", "read")
		expectTokens(t, f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh, "client_id": public.ClientID()}))
	})

	t.Run("public client with client_secret", func(t *testing.T) {
		g := f.grant(t, public, f.user, "", "read")
		expectTokens(t, f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh,
			"client_id": public.ClientID(), "client_secret": f.secret(t, public)}))
	})

	t.Run("missing refresh_token", func(t *testing.T) {
		res := f.token(t, map[string]string{"grant_type": "refresh_token", "client_id": "test-client-id"})
		expectOAuthError(t, res, http.StatusBadRequest, "invalid_request", "Missing refresh_token for refresh_token grant type")
	})

	t.Run("invalid client_id", func(t *testing.T) {
		res := f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": "invalid-refresh-token", "client_id": "test-client-id"})
		expectOAuthError(t, res, http.StatusBadRequest, "invalid_client", "Invalid client_id")
	})

	t.Run("confidential client without client_secret", func(t *testing.T) {
		g := f.grant(t, confidential, f.user, "", "read")
		res := f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh, "client_id": confidential.ClientID()})
		expectOAuthError(t, res, http.StatusBadRequest, "invalid_client", "Missing client_secret for confidential client")
	})

	t.Run("unknown refresh token", func(t *testing.T) {
		res := f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": "invalid-refresh-token", "client_id": public.ClientID()})
		expectOAuthError(t, res, http.StatusBadRequest, "invalid_grant", "refresh token is invalid")
	})

	t.Run("wrong client secret", func(t *testing.T) {
		g := f.grant(t, confidential, f.user, "", "read")
		res := f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh,
			"client_id": confidential.ClientID(), "client_secret": "ol_sk_wrong"})
		expectOAuthError(t, res, http.StatusBadRequest, "invalid_client", "Invalid client: client is invalid")
	})

	t.Run("token of another client", func(t *testing.T) {
		g := f.grant(t, confidential, f.user, "", "read")
		res := f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh, "client_id": public.ClientID()})
		expectOAuthError(t, res, http.StatusBadRequest, "invalid_grant", "Invalid grant: refresh token was issued to another client")
	})

	t.Run("extra scopes", func(t *testing.T) {
		g := f.grant(t, public, f.user, "", "read")
		res := f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh, "client_id": public.ClientID(), "scope": "read write"})
		expectOAuthError(t, res, http.StatusBadRequest, "invalid_scope", "Invalid scope: Unable to add extra scopes")
	})

	t.Run("fewer scopes", func(t *testing.T) {
		g := f.grant(t, public, f.user, "", "read", "write")
		res := f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh, "client_id": public.ClientID(), "scope": "read"})
		expectTokens(t, res)
		if res.JSON["scope"] != "read" {
			t.Fatalf("scope = %v", res.JSON["scope"])
		}
	})

	t.Run("json body", func(t *testing.T) {
		g := f.grant(t, public, f.user, "", "read")
		res := f.do(t, request{path: "/oauth/token", json: map[string]any{"grant_type": "refresh_token", "refresh_token": g.refresh, "client_id": public.ClientID()}})
		expectOAuthError(t, res, http.StatusBadRequest, "invalid_request", "Invalid request: content must be application/x-www-form-urlencoded")
	})

	t.Run("form with an upper case media type", func(t *testing.T) {
		g := f.grant(t, public, f.user, "", "read")
		values := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {g.refresh}, "client_id": {public.ClientID()}}
		res := f.do(t, request{path: "/oauth/token", form: values, header: map[string]string{"Content-Type": "Application/X-WWW-Form-Urlencoded"}})
		expectTokens(t, res)
	})

	t.Run("wrong client secret with an Authorization header", func(t *testing.T) {
		g := f.grant(t, confidential, f.user, "", "read")
		values := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {g.refresh},
			"client_id": {confidential.ClientID()}, "client_secret": {"ol_sk_wrong"}}
		res := f.do(t, request{path: "/oauth/token", form: values, header: map[string]string{"Authorization": "Bearer other"}})
		expectOAuthError(t, res, http.StatusUnauthorized, "invalid_client", "Invalid client: client is invalid")
		if res.Header().Get("WWW-Authenticate") == "" {
			t.Fatal("no WWW-Authenticate challenge")
		}
	})

	t.Run("unsupported grant type", func(t *testing.T) {
		res := f.token(t, map[string]string{"grant_type": "client_credentials", "client_id": confidential.ClientID(), "client_secret": f.secret(t, confidential)})
		expectOAuthError(t, res, http.StatusBadRequest, "unauthorized_client", "Unauthorized client: `grant_type` is invalid")
		res = f.token(t, map[string]string{"grant_type": "implicit", "client_id": confidential.ClientID(), "client_secret": f.secret(t, confidential)})
		expectOAuthError(t, res, http.StatusBadRequest, "unsupported_grant_type", "Unsupported grant type: `grant_type` is invalid")
	})
}

// rotate refreshes g's refresh token and returns the new refresh token.
func (f *fixture) rotate(t *testing.T, client oauth.Client, g grant) string {
	t.Helper()
	res := f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh,
		"client_id": client.ClientID(), "client_secret": f.secret(t, client)})
	expectTokens(t, res)
	return res.JSON["refresh_token"].(string)
}

// backdateRotation moves the revocation of g outside the reuse interval, so
// that a replay is genuine reuse rather than a concurrent refresh.
func (f *fixture) backdateRotation(t *testing.T, g grant) {
	t.Helper()
	_, err := f.app.DB().Update(oauth.AuthenticationsCollection,
		dbx.Params{"deletedAt": types.NowDateTime().Add(-time.Minute).String()}, dbx.HashExp{"id": g.record.Id}).Execute()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRefreshTokenReuse(t *testing.T) {
	f := setup(t)
	client := f.client(t, clientOpts{team: f.team, creator: f.admin})
	replay := func(g grant) testutil.Response {
		return f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": g.refresh,
			"client_id": client.ClientID(), "client_secret": f.secret(t, client)})
	}

	t.Run("revokes the whole grant", func(t *testing.T) {
		g := f.grant(t, client, f.user, "", "read")
		next := f.rotate(t, client, g)
		f.backdateRotation(t, g)
		other := f.grant(t, client, f.user, "", "read")

		expectOAuthError(t, replay(g), http.StatusBadRequest, "invalid_grant", "refresh token is invalid")
		if f.live(t, dbx.HashExp{"refreshTokenHash": security.SHA256(next)}) != 0 {
			t.Fatal("the rotated grant survived reuse")
		}
		if f.live(t, dbx.HashExp{"id": other.record.Id}) != 1 {
			t.Fatal("an unrelated grant was revoked")
		}
	})

	t.Run("revokes the grant's authorization codes", func(t *testing.T) {
		g := f.grant(t, client, f.user, "", "read")
		f.code(t, codeOpts{client: client, user: f.user, grantID: g.grID})
		f.rotate(t, client, g)
		f.backdateRotation(t, g)

		replay(g).Expect(t, http.StatusBadRequest)
		if n, _ := f.app.CountRecords(oauth.CodesCollection, dbx.HashExp{"grantId": g.grID}); n != 0 {
			t.Fatalf("%d codes survived reuse", n)
		}
	})

	t.Run("keeps the grant for a replay within the reuse interval", func(t *testing.T) {
		g := f.grant(t, client, f.user, "", "read")
		next := f.rotate(t, client, g)

		replay(g).Expect(t, http.StatusBadRequest)
		if f.live(t, dbx.HashExp{"refreshTokenHash": security.SHA256(next)}) != 1 {
			t.Fatal("a concurrent refresh revoked the grant")
		}
	})
}

// pkcePair is a code verifier and its S256 challenge.
func pkcePair() (verifier, challenge string) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestAuthorizationCodeGrant(t *testing.T) {
	f := setup(t)
	verifier, challenge := pkcePair()

	type codeGrant struct {
		client  oauth.Client
		grantID string
		form    map[string]string
	}
	build := func(t *testing.T, public, pkce bool) codeGrant {
		client := f.client(t, clientOpts{team: f.team, creator: f.admin})
		if public {
			client = f.publicClient(t)
		}
		o := codeOpts{client: client, user: f.user, grantID: uuid.NewString()}
		form := map[string]string{"grant_type": "authorization_code", "redirect_uri": client.RedirectURIs()[0],
			"client_id": client.ClientID(), "client_secret": f.secret(t, client)}
		if pkce {
			o.challenge = challenge
			form["code_verifier"] = verifier
		}
		form["code"] = f.code(t, o)
		return codeGrant{client, o.grantID, form}
	}
	without := func(form map[string]string, keys ...string) map[string]string {
		out := map[string]string{}
		for k, v := range form {
			if !slices.Contains(keys, k) {
				out[k] = v
			}
		}
		return out
	}

	t.Run("exchanges a code for tokens", func(t *testing.T) {
		g := build(t, false, false)
		res := f.token(t, g.form)
		expectTokens(t, res)
		if res.JSON["scope"] != "read" || f.live(t, dbx.HashExp{"grantId": g.grantID}) != 1 {
			t.Fatalf("unexpected grant: %v", res.JSON)
		}
	})

	t.Run("issues tokens to one of concurrent exchanges", func(t *testing.T) {
		g := build(t, false, false)
		var wg sync.WaitGroup
		statuses := make([]int, 2)
		for i := range statuses {
			wg.Add(1)
			go func() {
				defer wg.Done()
				statuses[i] = f.token(t, g.form).Code
			}()
		}
		wg.Wait()
		slices.Sort(statuses)
		if !slices.Equal(statuses, []int{200, 400}) {
			t.Fatalf("statuses = %v", statuses)
		}
		if n := f.live(t, dbx.HashExp{"grantId": g.grantID}); n != 1 {
			t.Fatalf("%d grants issued", n)
		}
	})

	t.Run("PKCE with client_secret for a confidential client", func(t *testing.T) {
		expectTokens(t, f.token(t, build(t, false, true).form))
	})

	t.Run("PKCE without client_secret for a public client", func(t *testing.T) {
		expectTokens(t, f.token(t, without(build(t, true, true).form, "client_secret")))
	})

	t.Run("PKCE without client_secret for a confidential client", func(t *testing.T) {
		g := build(t, false, true)
		res := f.token(t, without(g.form, "client_secret"))
		expectOAuthError(t, res, http.StatusBadRequest, "", "Missing client_secret for confidential client")
		if f.live(t, dbx.HashExp{"grantId": g.grantID}) != 0 {
			t.Fatal("a grant was issued")
		}
	})

	t.Run("basic auth", func(t *testing.T) {
		g := build(t, false, true)
		values := url.Values{}
		for k, v := range without(g.form, "client_id", "client_secret") {
			values.Set(k, v)
		}
		basic := base64.StdEncoding.EncodeToString([]byte(g.client.ClientID() + ":"))
		res := f.do(t, request{path: "/oauth/token", form: values, header: map[string]string{"Authorization": "Basic " + basic}})
		expectOAuthError(t, res, http.StatusBadRequest, "invalid_client", "Unsupported client authentication method")
		if f.live(t, dbx.HashExp{"grantId": g.grantID}) != 0 {
			t.Fatal("a grant was issued")
		}
	})

	t.Run("replayed code", func(t *testing.T) {
		g := build(t, false, false)
		f.token(t, g.form).Expect(t, http.StatusOK)
		expectOAuthError(t, f.token(t, g.form), http.StatusBadRequest, "invalid_grant", "Invalid grant: authorization code is invalid")
		if n := f.live(t, dbx.HashExp{"grantId": g.grantID}); n != 1 {
			t.Fatalf("%d grants issued", n)
		}
	})

	t.Run("wrong code verifier", func(t *testing.T) {
		g := build(t, false, true)
		form := without(g.form)
		form["code_verifier"] = strings.Repeat("a", 43)
		expectOAuthError(t, f.token(t, form), http.StatusBadRequest, "invalid_grant", "Invalid grant: code verifier is invalid")
	})

	t.Run("missing code verifier", func(t *testing.T) {
		g := build(t, false, true)
		expectOAuthError(t, f.token(t, without(g.form, "code_verifier")), http.StatusBadRequest, "invalid_grant", "Missing parameter: `code_verifier`")
	})

	t.Run("redirect_uri mismatch", func(t *testing.T) {
		g := build(t, false, false)
		form := without(g.form)
		form["redirect_uri"] = "https://example.com/other"
		expectOAuthError(t, f.token(t, form), http.StatusBadRequest, "invalid_request", "Invalid request: `redirect_uri` is invalid")
	})

	t.Run("code of another client", func(t *testing.T) {
		g := build(t, false, false)
		other := f.client(t, clientOpts{team: f.team, creator: f.admin})
		form := without(g.form)
		form["client_id"], form["client_secret"] = other.ClientID(), f.secret(t, other)
		expectOAuthError(t, f.token(t, form), http.StatusBadRequest, "invalid_grant", "Invalid grant: authorization code is invalid")
	})
}

// authorize posts the consent form as user.
func (f *fixture) authorize(t *testing.T, user *core.Record, body map[string]any) testutil.Response {
	t.Helper()
	return f.do(t, request{path: "/oauth/authorize", json: body,
		header: map[string]string{"Authorization": "Bearer " + testutil.Session(t, f.app, user)}})
}

func authorizeBody(c oauth.Client) map[string]any {
	return map[string]any{"client_id": c.ClientID(), "response_type": "code", "redirect_uri": c.RedirectURIs()[0], "state": "state", "scope": "read"}
}

func expectNoRedirect(t *testing.T, res testutil.Response, status int) {
	t.Helper()
	res.Expect(t, status)
	if res.Header().Get("Location") != "" {
		t.Fatalf("redirected to %s", res.Header().Get("Location"))
	}
}

func TestAuthorize(t *testing.T) {
	f := setup(t)

	t.Run("not with an API key", func(t *testing.T) {
		client := f.client(t, clientOpts{team: f.team, creator: f.admin})
		key := "ol_api_" + security.RandomString(38)
		testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": f.user.Id, "hash": security.SHA256(key), "scope": []string{"write"}})
		body := authorizeBody(client)
		body["scope"] = "read write"
		res := f.do(t, request{path: "/oauth/authorize", json: body, header: map[string]string{"Authorization": "Bearer " + key}})
		expectNoRedirect(t, res, http.StatusForbidden)
	})

	t.Run("not signed in", func(t *testing.T) {
		client := f.client(t, clientOpts{team: f.team, creator: f.admin})
		res := f.do(t, request{path: "/oauth/authorize", json: authorizeBody(client)})
		expectOAuthError(t, res, http.StatusUnauthorized, "invalid_client", "Authentication required")
	})

	t.Run("issues a code for a session", func(t *testing.T) {
		client := f.client(t, clientOpts{team: f.team, creator: f.admin})
		res := f.authorize(t, f.user, authorizeBody(client)).Expect(t, http.StatusFound)
		location, _ := url.Parse(res.Header().Get("Location"))
		if !strings.HasPrefix(location.String(), "https://example.com/callback?") || location.Query().Get("state") != "state" ||
			!strings.HasPrefix(location.Query().Get("code"), oauth.CodePrefix) {
			t.Fatalf("redirected to %s", location)
		}
	})

	t.Run("not to a DCR client when MCP is disabled", func(t *testing.T) {
		team := testutil.Save(t, f.app, "teams", map[string]any{"name": "No MCP", "preferences": map[string]any{"mcp": false}})
		user := testutil.User(t, f.app, team, "user@nomcp.test", "member")
		client := f.client(t, clientOpts{team: team})
		expectNoRedirect(t, f.authorize(t, user, authorizeBody(client)), http.StatusForbidden)

		t.Run("but to a user created client", func(t *testing.T) {
			admin := testutil.User(t, f.app, team, "admin@nomcp.test", "admin")
			client := f.client(t, clientOpts{team: team, creator: admin})
			f.authorize(t, user, authorizeBody(client)).Expect(t, http.StatusFound)
		})
	})

	t.Run("an empty scope in the body is no scope", func(t *testing.T) {
		client := f.client(t, clientOpts{team: f.team, creator: f.admin})
		body := authorizeBody(client)
		body["scope"] = ""
		f.authorize(t, f.user, body).Expect(t, http.StatusFound)
	})

	t.Run("denied in the query", func(t *testing.T) {
		client := f.client(t, clientOpts{team: f.team, creator: f.admin})
		body := authorizeBody(client)
		body["allowed"] = "true"
		res := f.do(t, request{path: "/oauth/authorize?allowed=false", json: body,
			header: map[string]string{"Authorization": "Bearer " + testutil.Session(t, f.app, f.user)}})
		expectOAuthError(t, res, http.StatusBadRequest, "access_denied", "Access denied")
	})

	t.Run("to a private-use scheme redirect URI", func(t *testing.T) {
		client := f.client(t, clientOpts{team: f.team, creator: f.admin, redirectURIs: []string{"com.example.app:/oauth2redirect"}})
		res := f.authorize(t, f.user, authorizeBody(client)).Expect(t, http.StatusFound)
		location := res.Header().Get("Location")
		if !strings.HasPrefix(location, "com.example.app:/oauth2redirect?") || !strings.Contains(location, "code=") || !strings.Contains(location, "state=state") {
			t.Fatalf("redirected to %s", location)
		}
	})

	t.Run("library errors", func(t *testing.T) {
		client := f.client(t, clientOpts{team: f.team, creator: f.admin})
		for _, tc := range []struct {
			change      map[string]any
			code, error string
		}{
			{map[string]any{"client_id": ""}, "invalid_request", "Missing client_id"},
			{map[string]any{"redirect_uri": "https://example.com/other"}, "invalid_client", "Invalid client: `redirect_uri` does not match client value"},
			{map[string]any{"state": ""}, "invalid_request", "Missing parameter: `state`"},
			{map[string]any{"allowed": "false"}, "access_denied", "Access denied: user denied access to application"},
			{map[string]any{"scope": "*"}, "invalid_scope", "Invalid scope: Requested scope is invalid"},
			{map[string]any{"response_type": "token"}, "unsupported_response_type", "Unsupported response type: `response_type` is not supported"},
			{map[string]any{"code_challenge": "abc", "code_challenge_method": "plain"}, "invalid_request", `"plain" is not allowed`},
		} {
			body := authorizeBody(client)
			for k, v := range tc.change {
				body[k] = v
			}
			expectOAuthError(t, f.authorize(t, f.user, body), http.StatusBadRequest, tc.code, tc.error)
		}
	})
}

// TestAuthorizationFlow runs the whole flow: consent, code exchange with
// PKCE, an API call with the access token, then a refresh.
func TestAuthorizationFlow(t *testing.T) {
	f := setup(t)
	client := f.publicClient(t)
	verifier, challenge := pkcePair()

	body := authorizeBody(client)
	body["code_challenge"] = challenge
	body["code_challenge_method"] = "S256"
	res := f.authorize(t, f.user, body).Expect(t, http.StatusFound)
	location, _ := url.Parse(res.Header().Get("Location"))

	res = f.token(t, map[string]string{"grant_type": "authorization_code", "code": location.Query().Get("code"),
		"redirect_uri": client.RedirectURIs()[0], "client_id": client.ClientID(), "code_verifier": verifier})
	expectTokens(t, res)
	access, refresh := res.JSON["access_token"].(string), res.JSON["refresh_token"].(string)

	api := f.as(t, f.user)
	api.Header.Set("Authorization", "Bearer "+access)
	api.Post("/api/oauthAuthentications.list", nil).Expect(t, http.StatusOK)

	expectTokens(t, f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": refresh, "client_id": client.ClientID()}))
	api.Post("/api/oauthAuthentications.list", nil).Expect(t, http.StatusUnauthorized)
}
