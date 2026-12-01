package auth_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

// identity is what the fake OIDC provider returns from its userinfo endpoint.
type identity struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
}

// fakeIdP is a minimal OIDC provider: /authorize signs in whoever is set as
// next, /token checks the PKCE verifier, /userinfo returns the identity.
type fakeIdP struct {
	*httptest.Server
	mu         sync.Mutex
	next       identity
	codes      map[string]identity
	challenges map[string]string
	tokens     map[string]identity
}

func newIdP(t *testing.T) *fakeIdP {
	idp := &fakeIdP{
		codes:      map[string]identity{},
		challenges: map[string]string{},
		tokens:     map[string]identity{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
			http.Error(w, "PKCE required", http.StatusBadRequest)
			return
		}
		idp.mu.Lock()
		code := "code-" + q.Get("state")
		idp.codes[code] = idp.next
		idp.challenges[code] = q.Get("code_challenge")
		idp.mu.Unlock()
		redirect, _ := url.Parse(q.Get("redirect_uri"))
		rq := redirect.Query()
		rq.Set("code", code)
		rq.Set("state", q.Get("state"))
		redirect.RawQuery = rq.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		code := r.PostForm.Get("code")
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		idp.mu.Lock()
		defer idp.mu.Unlock()
		who, ok := idp.codes[code]
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != idp.challenges[code] {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		delete(idp.codes, code)
		token := "token-" + code
		idp.tokens[token] = who
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": token, "token_type": "Bearer", "expires_in": 3600,
		})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		who, ok := idp.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		idp.mu.Unlock()
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(who)
	})
	idp.Server = httptest.NewServer(mux)
	t.Cleanup(idp.Close)
	return idp
}

type env struct {
	t   *testing.T
	app core.App
	idp *fakeIdP
	srv *httptest.Server
}

func setup(t *testing.T, cfg auth.Config) *env {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}

	idp := newIdP(t)
	if err := auth.ConfigureProviders(app, []core.OAuth2ProviderConfig{{
		Name:         "oidc",
		ClientId:     "outline",
		ClientSecret: "secret",
		AuthURL:      idp.URL + "/authorize",
		TokenURL:     idp.URL + "/token",
		UserInfoURL:  idp.URL + "/userinfo",
		DisplayName:  "Acme SSO",
	}}); err != nil {
		t.Fatal(err)
	}

	auth.Register(app, cfg)
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	se := &core.ServeEvent{App: app, Router: router}
	if err := app.OnServe().Trigger(se, func(e *core.ServeEvent) error { return nil }); err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &env{t: t, app: app, idp: idp, srv: srv}
}

// browser is an HTTP client with its own cookies that follows redirects
// through the provider and stops when it is sent back into the app.
type browser struct {
	*http.Client
	env *env
}

func (e *env) browser() *browser {
	jar, _ := cookiejar.New(nil)
	srvURL, _ := url.Parse(e.srv.URL)
	return &browser{env: e, Client: &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Host == srvURL.Host && !strings.HasPrefix(req.URL.Path, "/auth/") {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}}
}

// signIn runs the whole sign-in as who and returns where the app sent the
// browser afterwards.
func (b *browser) signIn(who identity) string {
	b.env.t.Helper()
	b.env.idp.mu.Lock()
	b.env.idp.next = who
	b.env.idp.mu.Unlock()
	res, err := b.Get(b.env.srv.URL + "/auth/oidc")
	if err != nil {
		b.env.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusFound {
		b.env.t.Fatalf("expected a redirect, got %d", res.StatusCode)
	}
	return res.Header.Get("Location")
}

func (b *browser) post(path string) (int, map[string]any) {
	b.env.t.Helper()
	res, err := b.Post(b.env.srv.URL+path, "application/json", strings.NewReader("{}"))
	if err != nil {
		b.env.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body)
	return res.StatusCode, body
}

func (b *browser) info() (int, map[string]any) {
	status, body := b.post("/api/auth.info")
	data, _ := body["data"].(map[string]any)
	return status, data
}

func field(data map[string]any, obj, key string) string {
	m, _ := data[obj].(map[string]any)
	s, _ := m[key].(string)
	return s
}

func count(t *testing.T, app core.App, collection string, where dbx.Expression) int {
	t.Helper()
	n, err := app.CountRecords(collection, where)
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

var ada = identity{Sub: "ada-1", Email: "ada@acme.com", EmailVerified: true, Name: "Ada"}

func TestFirstSignInCreatesWorkspaceAndSession(t *testing.T) {
	e := setup(t, auth.Config{})
	b := e.browser()

	if loc := b.signIn(ada); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	status, data := b.info()
	if status != http.StatusOK {
		t.Fatalf("auth.info: %d", status)
	}
	if field(data, "user", "email") != "ada@acme.com" || field(data, "user", "role") != "admin" {
		t.Fatalf("unexpected user: %v", data["user"])
	}
	if field(data, "team", "name") != "Outline" || field(data, "team", "subdomain") != "acme" {
		t.Fatalf("unexpected team: %v", data["team"])
	}

	// The account holds the identity: one account, one linked identity, and
	// the workspace user points at the account.
	account, err := e.app.FindAuthRecordByEmail(auth.AccountsCollection, "ada@acme.com")
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, e.app, core.CollectionNameExternalAuths, dbx.HashExp{"recordRef": account.Id, "provider": "oidc", "providerId": "ada-1"}); n != 1 {
		t.Fatalf("expected 1 linked identity, got %d", n)
	}
	if n := count(t, e.app, "users", dbx.HashExp{"accountId": account.Id}); n != 1 {
		t.Fatalf("expected 1 user for the account, got %d", n)
	}
	providerHost, _ := url.Parse(e.idp.URL)
	if n := count(t, e.app, "authentication_providers", dbx.HashExp{"name": "oidc", "providerId": providerHost.Hostname()}); n != 1 {
		t.Fatalf("expected the OIDC host as the provider id, got %d providers", n)
	}

	// Signing in again reuses everything.
	b2 := e.browser()
	b2.signIn(ada)
	if n := count(t, e.app, "users", nil); n != 1 {
		t.Fatalf("expected 1 user after signing in again, got %d", n)
	}
	if n := count(t, e.app, auth.AccountsCollection, nil); n != 1 {
		t.Fatalf("expected 1 account after signing in again, got %d", n)
	}
	if n := count(t, e.app, "user_authentications", nil); n != 1 {
		t.Fatalf("expected 1 user authentication, got %d", n)
	}
}

func TestSecondPersonJoinsAsMember(t *testing.T) {
	e := setup(t, auth.Config{})
	e.browser().signIn(ada)

	b := e.browser()
	if loc := b.signIn(identity{Sub: "bob-1", Email: "bob@acme.com", EmailVerified: true, Name: "Bob"}); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	_, data := b.info()
	if field(data, "user", "role") != "member" {
		t.Fatalf("expected member, got %v", data["user"])
	}
	if n := count(t, e.app, "teams", nil); n != 1 {
		t.Fatalf("expected 1 team, got %d", n)
	}
}

func TestWorkspaceRules(t *testing.T) {
	e := setup(t, auth.Config{})
	e.browser().signIn(ada)
	team, err := e.app.FindFirstRecordByFilter("teams", "id != ''")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := e.app.FindFirstRecordByData("users", "email", "ada@acme.com")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("allowed domains", func(t *testing.T) {
		domains, _ := e.app.FindCollectionByNameOrId("team_domains")
		d := core.NewRecord(domains)
		d.Load(map[string]any{"teamId": team.Id, "createdById": admin.Id, "name": "acme.com"})
		if err := e.app.Save(d); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = e.app.Delete(d) })

		loc := e.browser().signIn(identity{Sub: "eve-1", Email: "eve@other.com", EmailVerified: true, Name: "Eve"})
		if loc != "/?notice=domain-not-allowed" {
			t.Fatalf("expected domain-not-allowed, got %q", loc)
		}
		// Unverified emails cannot pass allowed domains.
		loc = e.browser().signIn(identity{Sub: "mal-1", Email: "mallory@acme.com", EmailVerified: false, Name: "Mallory"})
		if loc != "/?notice=invalid-authentication" {
			t.Fatalf("expected invalid-authentication, got %q", loc)
		}
	})

	t.Run("unverified email cannot take over an existing user", func(t *testing.T) {
		b := e.browser()
		loc := b.signIn(identity{Sub: "attacker", Email: "ada@acme.com", EmailVerified: false, Name: "Not Ada"})
		if loc != "/?notice=invalid-authentication" {
			t.Fatalf("expected invalid-authentication, got %q", loc)
		}
		if status, _ := b.info(); status != http.StatusUnauthorized {
			t.Fatalf("expected no session, got %d", status)
		}
	})

	t.Run("invite required", func(t *testing.T) {
		team.Set("inviteRequired", true)
		if err := e.app.Save(team); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			team.Set("inviteRequired", false)
			_ = e.app.Save(team)
		})

		loc := e.browser().signIn(identity{Sub: "carol-1", Email: "carol@acme.com", EmailVerified: true, Name: "Carol"})
		if loc != "/?notice=invite-required" {
			t.Fatalf("expected invite-required, got %q", loc)
		}

		// An invited user is a user record with no account yet.
		users, _ := e.app.FindCollectionByNameOrId("users")
		invite := core.NewRecord(users)
		invite.Load(map[string]any{"teamId": team.Id, "email": "Dan@acme.com", "name": "Dan", "role": "viewer", "invitedById": admin.Id})
		if err := e.app.Save(invite); err != nil {
			t.Fatal(err)
		}
		b := e.browser()
		if loc := b.signIn(identity{Sub: "dan-1", Email: "dan@acme.com", EmailVerified: true, Name: "Dan D"}); loc != "/home" {
			t.Fatalf("expected the invite to be accepted, got %q", loc)
		}
		_, data := b.info()
		if field(data, "user", "id") != invite.Id || field(data, "user", "role") != "viewer" {
			t.Fatalf("expected the invited user, got %v", data["user"])
		}
	})

	t.Run("disabled provider", func(t *testing.T) {
		provider, err := e.app.FindFirstRecordByData("authentication_providers", "name", "oidc")
		if err != nil {
			t.Fatal(err)
		}
		provider.Set("enabled", false)
		if err := e.app.Save(provider); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			provider.Set("enabled", true)
			_ = e.app.Save(provider)
		})
		if loc := e.browser().signIn(ada); loc != "/?notice=authentication-provider-disabled" {
			t.Fatalf("expected authentication-provider-disabled, got %q", loc)
		}
	})

	t.Run("suspended user", func(t *testing.T) {
		admin.Set("suspendedAt", "2026-12-01 00:00:00.000Z")
		if err := e.app.Save(admin); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			admin.Set("suspendedAt", "")
			_ = e.app.Save(admin)
		})
		if loc := e.browser().signIn(ada); loc != "/?notice=user-suspended" {
			t.Fatalf("expected user-suspended, got %q", loc)
		}
	})
}

func TestForgedCallbackIsRejected(t *testing.T) {
	e := setup(t, auth.Config{})
	b := e.browser()
	// A callback without the state cookie set by /auth/oidc, eg a link an
	// attacker sends with their own code.
	res, err := b.Get(e.srv.URL + "/auth/oidc.callback?code=code-x&state=x")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if loc := res.Header.Get("Location"); loc != "/?notice=auth-error" {
		t.Fatalf("expected auth-error, got %q", loc)
	}
}

func TestSignOutRevokesSession(t *testing.T) {
	e := setup(t, auth.Config{})
	b := e.browser()
	b.signIn(ada)
	srvURL, _ := url.Parse(e.srv.URL)
	var token string
	for _, c := range b.Jar.Cookies(srvURL) {
		if c.Name == auth.SessionCookie {
			token = c.Value
		}
	}
	if token == "" {
		t.Fatal("expected a session cookie")
	}

	if status, _ := b.post("/api/auth.delete"); status != http.StatusOK {
		t.Fatalf("auth.delete: %d", status)
	}
	if status, _ := b.info(); status != http.StatusUnauthorized {
		t.Fatalf("expected 401 after sign out, got %d", status)
	}

	// The old token no longer works, even when sent as a bearer token.
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/auth.info", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected the old token to be revoked, got %d", res.StatusCode)
	}
}

func TestSessionIsBoundToItsWorkspace(t *testing.T) {
	e := setup(t, auth.Config{CloudHosted: true, URL: "http://outline.test"})
	app := e.app

	// Two workspaces, and one account with a user in each.
	teams, _ := app.FindCollectionByNameOrId("teams")
	users, _ := app.FindCollectionByNameOrId("users")
	accounts, _ := app.FindCollectionByNameOrId(auth.AccountsCollection)
	account := core.NewRecord(accounts)
	account.SetEmail("ada@acme.com")
	account.SetRandomPassword()
	if err := app.Save(account); err != nil {
		t.Fatal(err)
	}
	var teamIDs []string
	for _, sub := range []string{"one", "two"} {
		team := core.NewRecord(teams)
		team.Load(map[string]any{"name": sub, "subdomain": sub})
		if err := app.Save(team); err != nil {
			t.Fatal(err)
		}
		user := core.NewRecord(users)
		user.Load(map[string]any{"teamId": team.Id, "email": "ada@acme.com", "name": "Ada", "role": "member", "accountId": account.Id})
		if err := app.Save(user); err != nil {
			t.Fatal(err)
		}
		teamIDs = append(teamIDs, team.Id)
	}

	token, err := auth.NewSessionToken(account, teamIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	call := func(host string) int {
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/auth.info", strings.NewReader("{}"))
		req.Host = host
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: token})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if status := call("one.outline.test"); status != http.StatusOK {
		t.Fatalf("expected the session to work in its workspace, got %d", status)
	}
	if status := call("two.outline.test"); status != http.StatusUnauthorized {
		t.Fatalf("expected the session to be refused in another workspace, got %d", status)
	}
}

func TestAuthConfigListsProviders(t *testing.T) {
	e := setup(t, auth.Config{})
	status, body := e.browser().post("/api/auth.config")
	if status != http.StatusOK {
		t.Fatalf("auth.config: %d", status)
	}
	data, _ := body["data"].(map[string]any)
	providers, _ := data["providers"].([]any)
	if len(providers) != 1 {
		t.Fatalf("expected 1 provider, got %v", data["providers"])
	}
	p, _ := providers[0].(map[string]any)
	if p["id"] != "oidc" || p["name"] != "Acme SSO" || p["authUrl"] != "/auth/oidc" {
		t.Fatalf("unexpected provider: %v", p)
	}
}

func TestPocketBaseAuthEndpointIsClosed(t *testing.T) {
	e := setup(t, auth.Config{})
	e.browser().signIn(ada)
	links := count(t, e.app, core.CollectionNameExternalAuths, nil)

	// Get a valid code from the provider for Ada's address with another
	// identity, then try PocketBase's own endpoint with it. It would link
	// the identity to Ada's account by email without Outline's rules.
	e.idp.mu.Lock()
	e.idp.next = identity{Sub: "other-ada", Email: "ada@acme.com", EmailVerified: true, Name: "Ada"}
	e.idp.mu.Unlock()
	verifier := strings.Repeat("v", 64)
	sum := sha256.Sum256([]byte(verifier))
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := noFollow.Get(e.idp.URL + "/authorize?state=s1&redirect_uri=http://x/cb&code_challenge_method=S256&code_challenge=" +
		base64.RawURLEncoding.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	loc, _ := url.Parse(res.Header.Get("Location"))

	body, _ := json.Marshal(map[string]any{
		"provider": "oidc", "code": loc.Query().Get("code"), "codeVerifier": verifier, "redirectURL": "http://x/cb",
	})
	res, err = http.Post(e.srv.URL+"/api/collections/accounts/auth-with-oauth2", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("expected PocketBase's OAuth2 endpoint to refuse, got %d", res.StatusCode)
	}
	if n := count(t, e.app, core.CollectionNameExternalAuths, nil); n != links {
		t.Fatalf("expected no new linked identity, got %d (was %d)", n, links)
	}
}
