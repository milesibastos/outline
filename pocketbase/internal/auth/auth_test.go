package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
	"github.com/milesibastos/outline/pocketbase/records"
)

// identity is what the fake OIDC provider returns from its userinfo endpoint.
type identity struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	Nickname      string `json:"nickname,omitempty"`
}

// fakeIdP is a minimal OIDC provider: /authorize signs in whoever is set as
// next, /token checks the PKCE verifier, /userinfo returns the identity.
type fakeIdP struct {
	*httptest.Server
	mu   sync.Mutex
	next identity

	// sparse makes /userinfo return only "sub", as ADFS does; the rest is
	// in the id_token.
	sparse bool

	// refresh is the refresh token /token returns, if any. It can be
	// exchanged for a new access token while it is in refreshes.
	refresh   string
	refreshes map[string]identity

	// basicOnly makes /token take the client's credentials only from the
	// Authorization header (client_secret_basic), not from the form.
	basicOnly bool

	// rejectClient makes /token refuse refreshes with invalid_client, as a
	// provider whose client secret was rotated.
	rejectClient bool

	// onUserInfo, when set, runs while /userinfo handles a request.
	onUserInfo func()

	// fail makes a path answer with a status, as a provider that is down,
	// and failBody, when set, with that body instead of a JSON error.
	fail       map[string]int
	failBody   string
	codes      map[string]identity
	challenges map[string]string
	tokens     map[string]identity
}

func newIdP(t *testing.T) *fakeIdP {
	idp := &fakeIdP{
		refreshes:  map[string]identity{},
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
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("grant_type") == "refresh_token" {
			secret := r.PostForm.Get("client_secret")
			if idp.basicOnly {
				secret = ""
			}
			if _, s, basic := r.BasicAuth(); basic {
				secret = s
			}
			if idp.rejectClient {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
				return
			}
			who, ok := idp.refreshes[r.PostForm.Get("refresh_token")]
			if !ok || secret != "secret" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			token := "refreshed-" + r.PostForm.Get("refresh_token")
			idp.tokens[token] = who
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": 3600})
			return
		}
		who, ok := idp.codes[code]
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != idp.challenges[code] {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		delete(idp.codes, code)
		token := "token-" + code
		idp.tokens[token] = who
		claims, _ := json.Marshal(who)
		res := map[string]any{
			"access_token": token, "token_type": "Bearer", "expires_in": 3600,
			"id_token": "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(claims) + ".",
		}
		if idp.refresh != "" {
			res["refresh_token"] = idp.refresh
			idp.refreshes[idp.refresh] = who
		}
		_ = json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		who, ok := idp.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		onUserInfo := idp.onUserInfo
		idp.mu.Unlock()
		if onUserInfo != nil {
			onUserInfo()
		}
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if idp.sparse {
			_ = json.NewEncoder(w).Encode(map[string]string{"sub": who.Sub})
			return
		}
		_ = json.NewEncoder(w).Encode(who)
	})
	idp.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		status, body := idp.fail[r.URL.Path], idp.failBody
		idp.mu.Unlock()
		if status != 0 {
			if body == "" {
				body = `{"error":"unavailable"}`
			}
			http.Error(w, body, status)
			return
		}
		mux.ServeHTTP(w, r)
	}))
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
	return setupWithQueue(t, cfg, nil)
}

// setupWithQueue is setup with q as the queue that records the events of
// sign-ins and passkeys.
func setupWithQueue(t *testing.T, cfg auth.Config, q auth.Queue) *env {
	t.Helper()
	if cfg.SecretKey == "" {
		cfg.SecretKey = "test-secret"
	}
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}

	idp := newIdP(t)
	e := &env{t: t, app: app, idp: idp}
	e.configureOIDC(nil)

	auth.Register(app, cfg, q)
	if q != nil {
		events.Register(app, q, auth.Audited...)
	}
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	api.AllowOutlineTokens(router)
	if cfg.SecretKey != "" {
		// main.go attaches the CSRF cookie through the files package.
		router.Bind(api.AttachCSRFToken(cfg.SecretKey))
	}
	se := &core.ServeEvent{App: app, Router: router}
	if err := app.OnServe().Trigger(se, func(e *core.ServeEvent) error { return nil }); err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	return e
}

// configureOIDC points the oidc provider at the fake IdP, with extra settings.
func (e *env) configureOIDC(extra map[string]any) {
	e.t.Helper()
	if err := auth.ConfigureProviders(e.app, []core.OAuth2ProviderConfig{{
		Name:         "oidc",
		ClientId:     "outline",
		ClientSecret: "secret",
		AuthURL:      e.idp.URL + "/authorize",
		TokenURL:     e.idp.URL + "/token",
		UserInfoURL:  e.idp.URL + "/userinfo",
		DisplayName:  "Acme SSO",
		Extra:        extra,
	}}); err != nil {
		e.t.Fatal(err)
	}
}

// browser is an HTTP client with its own cookies that follows redirects
// through the provider and stops when it is sent back into the app.
type browser struct {
	*http.Client
	env *env
	// base is the origin requests go to; the test server when empty.
	base string
}

func (b *browser) url(path string) string {
	if b.base != "" {
		return b.base + path
	}
	return b.env.srv.URL + path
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

// cloudBrowser is a browser for a cloud-hosted app at app.outline.test, with
// workspaces at <subdomain>.outline.test, all served by the test server.
func (e *env) cloudBrowser() *browser {
	jar, _ := cookiejar.New(nil)
	dialer := &net.Dialer{}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasSuffix(strings.Split(addr, ":")[0], "outline.test") {
			addr = e.srv.Listener.Addr().String()
		}
		return dialer.DialContext(ctx, network, addr)
	}}
	return &browser{env: e, base: "http://app.outline.test", Client: &http.Client{
		Jar:       jar,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if strings.HasSuffix(req.URL.Hostname(), "outline.test") && !strings.HasPrefix(req.URL.Path, "/auth/") {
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
	return b.signInAt(b.url(""), who)
}

// signInAt is signIn started from the given origin.
func (b *browser) signInAt(origin string, who identity) string {
	b.env.t.Helper()
	b.env.idp.mu.Lock()
	b.env.idp.next = who
	b.env.idp.mu.Unlock()
	return b.follow(origin + "/auth/oidc")
}

// follow starts a sign-in at u and returns where the app sent the browser
// at the end.
func (b *browser) follow(u string) string {
	b.env.t.Helper()
	res, err := b.Get(u)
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
	return b.postTo(b.url(path))
}

func (b *browser) postTo(u string) (int, map[string]any) {
	b.env.t.Helper()
	return b.postBodyTo(u, "{}")
}

// postBody posts a JSON body to path and decodes the JSON answer.
func (b *browser) postBody(path, body string) (int, map[string]any) {
	b.env.t.Helper()
	return b.postBodyTo(b.url(path), body)
}

func (b *browser) postBodyTo(u, body string) (int, map[string]any) {
	b.env.t.Helper()
	res, err := b.Post(u, "application/json", strings.NewReader(body))
	return decode(b.env.t, res, err)
}

// csrfPost posts body to path with the browser's cookies and the CSRF token
// from the cookie the app set, as the web client does for changes.
func (b *browser) csrfPost(path, body string) (int, map[string]any) {
	b.env.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, b.url(path), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(api.CSRFHeaderName, b.csrfToken())
	res, err := b.Do(req)
	return decode(b.env.t, res, err)
}

// csrfToken is the browser's CSRF cookie. Signing in clears it, and the
// web client's next page load mints a fresh one, so a missing cookie is
// fetched with a safe request.
func (b *browser) csrfToken() string {
	b.env.t.Helper()
	u, _ := url.Parse(b.url("/"))
	for range 2 {
		for _, c := range b.Jar.Cookies(u) {
			if c.Name == api.CSRFCookieName {
				return c.Value
			}
		}
		res, err := b.Get(b.url("/api/health"))
		if err != nil {
			b.env.t.Fatal(err)
		}
		res.Body.Close()
	}
	return ""
}

// decode reads a response's status and JSON body.
func decode(t *testing.T, res *http.Response, err error) (int, map[string]any) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	data := map[string]any{}
	_ = json.Unmarshal(raw, &data)
	return res.StatusCode, data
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

	// Account emails match ignoring case.
	if found, err := e.app.FindAuthRecordByEmail(auth.AccountsCollection, "ADA@acme.com"); err != nil || found.Id != account.Id {
		t.Fatalf("expected the account by email in another case, got %v", err)
	}

	// New records get the Node server's defaults.
	user, err := e.app.FindFirstRecordByData("users", "email", "ada@acme.com")
	if err != nil {
		t.Fatal(err)
	}
	team, err := e.app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		t.Fatal(err)
	}
	if policy.TeamPreference(team, "membersCanInvite") != true || team.GetDateTime("lastActiveAt").IsZero() {
		t.Fatalf("expected Team.setPreferences on the new workspace: %s, lastActiveAt %v", team.GetString("preferences"), team.GetDateTime("lastActiveAt"))
	}
	if !team.GetBool("passkeysEnabled") || len(user.GetString("jwtSecret")) != 128 || user.GetString("language") != "en_US" {
		t.Fatalf("unexpected defaults: passkeysEnabled=%v jwtSecret=%d language=%q",
			team.GetBool("passkeysEnabled"), len(user.GetString("jwtSecret")), user.GetString("language"))
	}

	// The rest start at the column defaults of Outline's schema. The web app
	// reads notificationSettings as an object, and failed with null.
	if got := string(records.JSON(user, "notificationSettings")); got != "{}" || team.GetString("defaultUserRole") != "member" || !team.GetBool("sharing") {
		t.Fatalf("column defaults not applied: notificationSettings=%s team=%v", got, team.FieldsData())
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
	if loc := res.Header.Get("Location"); loc != "/?notice=auth-error&description=Missing+or+expired+sign-in+state" {
		t.Fatalf("expected auth-error, got %q", loc)
	}
}

func TestSignOutRevokesSession(t *testing.T) {
	e := setup(t, auth.Config{SecretKey: "test-secret"})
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

	// Signing out with the cookie needs the CSRF token.
	if status, data := b.post("/api/auth.delete"); status != http.StatusForbidden || data["error"] != "csrf_error" {
		t.Fatalf("expected a CSRF error, got %d %v", status, data)
	}
	if status, _ := b.csrfPost("/api/auth.delete", "{}"); status != http.StatusOK {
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

	token, err := auth.NewSessionToken(account, teamIDs[0], "")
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

	// It stays closed even with the collection's OAuth2 switch on.
	accounts, err := e.app.FindCollectionByNameOrId(auth.AccountsCollection)
	if err != nil {
		t.Fatal(err)
	}
	accounts.OAuth2.Enabled = true
	if err := e.app.Save(accounts); err != nil {
		t.Fatal(err)
	}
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

func TestUnverifiedEmailCanSignUp(t *testing.T) {
	e := setup(t, auth.Config{})
	b := e.browser()
	if loc := b.signIn(identity{Sub: "u-1", Email: "u@acme.com", EmailVerified: false, Name: "U"}); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	if status, data := b.info(); status != http.StatusOK || field(data, "user", "email") != "u@acme.com" {
		t.Fatalf("auth.info: %d %v", status, data)
	}
}

func TestDeletedUserCanSignInAgain(t *testing.T) {
	e := setup(t, auth.Config{})
	e.browser().signIn(ada)
	bob := identity{Sub: "bob-1", Email: "bob@acme.com", EmailVerified: true, Name: "Bob"}
	e.browser().signIn(bob)
	user, err := e.app.FindFirstRecordByData("users", "email", "bob@acme.com")
	if err != nil {
		t.Fatal(err)
	}
	user.Set("deletedAt", "2026-12-01 00:00:00.000Z")
	if err := e.app.Save(user); err != nil {
		t.Fatal(err)
	}

	b := e.browser()
	if loc := b.signIn(bob); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	if _, data := b.info(); field(data, "user", "id") == user.Id {
		t.Fatalf("expected a new user, got the deleted one")
	}
}

func TestCloudHostedSignIn(t *testing.T) {
	e := setup(t, auth.Config{CloudHosted: true, URL: "http://app.outline.test"})

	// The first sign-in, from the app's host, creates a workspace and ends
	// on its subdomain with a working session.
	b := e.cloudBrowser()
	if loc := b.signIn(ada); loc != "http://acme.outline.test/home" {
		t.Fatalf("expected the workspace's home, got %q", loc)
	}
	if status, _ := b.postTo("http://acme.outline.test/api/auth.info"); status != http.StatusOK {
		t.Fatalf("auth.info on the workspace: %d", status)
	}

	// A sign-in started on the workspace's subdomain finishes too.
	b = e.cloudBrowser()
	if loc := b.signInAt("http://acme.outline.test", ada); loc != "http://acme.outline.test/home" {
		t.Fatalf("expected the workspace's home, got %q", loc)
	}

	// A workspace with a custom domain is sent to its subdomain, which the
	// session cookie reaches, when the sign-in finishes on another host.
	acme, err := e.app.FindFirstRecordByData("teams", "subdomain", "acme")
	if err != nil {
		t.Fatal(err)
	}
	acme.Set("domain", "docs.acme.test")
	if err := e.app.Save(acme); err != nil {
		t.Fatal(err)
	}
	b = e.cloudBrowser()
	if loc := b.signInAt("http://acme.outline.test", ada); loc != "http://acme.outline.test/home" {
		t.Fatalf("expected the workspace's subdomain, got %q", loc)
	}

	// A workspace without the provider does not get it connected.
	teams, _ := e.app.FindCollectionByNameOrId("teams")
	two := core.NewRecord(teams)
	two.Load(map[string]any{"name": "Two", "subdomain": "two"})
	if err := e.app.Save(two); err != nil {
		t.Fatal(err)
	}
	loc := e.cloudBrowser().signInAt("http://two.outline.test", identity{Sub: "eve-1", Email: "eve@evil.com", EmailVerified: true, Name: "Eve"})
	if loc != "/?notice=invalid-authentication" {
		t.Fatalf("expected invalid-authentication, got %q", loc)
	}
	if n := count(t, e.app, "authentication_providers", dbx.HashExp{"teamId": two.Id}); n != 0 {
		t.Fatalf("expected no provider for the workspace, got %d", n)
	}
}

func TestSubdomainIsNormalized(t *testing.T) {
	for email, subdomain := range map[string]string{"ada@ACME.com": "acme", "ada@my_corp.com": "mycorp", "ada@ab.io": "team", "ada@app.io": "team"} {
		e := setup(t, auth.Config{})
		if loc := e.browser().signIn(identity{Sub: "ada-1", Email: email, EmailVerified: true, Name: "Ada"}); loc != "/home" {
			t.Fatalf("%s: expected /home, got %q", email, loc)
		}
		if n := count(t, e.app, "teams", dbx.HashExp{"subdomain": subdomain}); n != 1 {
			t.Fatalf("%s: expected subdomain %q", email, subdomain)
		}
	}
}

func TestGoogleEmailMatch(t *testing.T) {
	e := setup(t, auth.Config{})
	e.browser().signIn(ada)
	team, err := e.app.FindFirstRecordByFilter("teams", "id != ''")
	if err != nil {
		t.Fatal(err)
	}
	providers, _ := e.app.FindCollectionByNameOrId("authentication_providers")
	google := core.NewRecord(providers)
	google.Load(map[string]any{"name": "google", "providerId": "acme.com", "enabled": true, "teamId": team.Id})
	if err := e.app.Save(google); err != nil {
		t.Fatal(err)
	}
	users, _ := e.app.FindCollectionByNameOrId("users")
	invite := core.NewRecord(users)
	invite.Load(map[string]any{"teamId": team.Id, "email": "dan@gmail.com", "name": "Dan", "role": "member"})
	if err := e.app.Save(invite); err != nil {
		t.Fatal(err)
	}

	// A personal account has no Workspace domain, so it signs in to an
	// existing user by email alone.
	gmail := func(sub, email string) auth.Profile {
		return auth.Profile{Provider: "google", ProviderDisplayName: "Google", Subject: sub, Email: email, EmailVerified: true, Name: "Gmail"}
	}
	result, err := auth.Provision(e.app, auth.Config{}, nil, team.Id, gmail("g-dan", "dan@gmail.com"), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if result.User.Id != invite.Id {
		t.Fatalf("expected the invited user, got %s", result.User.Id)
	}
	if n := count(t, e.app, "user_authentications", dbx.HashExp{"userId": invite.Id}); n != 0 {
		t.Fatalf("expected no user authentication for an email match, got %d", n)
	}

	// Without a matching user or allowed domains it is refused.
	if _, err := auth.Provision(e.app, auth.Config{}, nil, team.Id, gmail("g-eve", "eve@gmail.com"), "127.0.0.1"); err == nil {
		t.Fatal("expected a personal account without a user to be refused")
	}
}

func TestOIDCClaimsAndTokens(t *testing.T) {
	e := setup(t, auth.Config{})
	e.configureOIDC(map[string]any{"scopes": "openid email groups", "usernameClaim": "nickname"})

	// The configured scopes are requested.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := noFollow.Get(e.srv.URL + "/auth/oidc")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if loc, _ := url.Parse(res.Header.Get("Location")); loc.Query().Get("scope") != "openid email groups" {
		t.Fatalf("expected the configured scopes, got %q", loc.Query().Get("scope"))
	}

	// Userinfo holds only "sub": the email comes from the id_token and the
	// name from the configured claim.
	e.idp.mu.Lock()
	e.idp.sparse = true
	e.idp.refresh = "refresh-1"
	e.idp.mu.Unlock()
	nick := identity{Sub: "nick-1", Email: "nick@acme.com", EmailVerified: true, Nickname: "Nick"}
	b := e.browser()
	if loc := b.signIn(nick); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	if _, data := b.info(); field(data, "user", "email") != "nick@acme.com" || field(data, "user", "name") != "Nick" {
		t.Fatalf("unexpected user: %v", data["user"])
	}

	// A later sign-in without a refresh token keeps the stored one.
	e.idp.mu.Lock()
	e.idp.refresh = ""
	e.idp.mu.Unlock()
	e.browser().signIn(nick)
	stored, err := e.app.FindFirstRecordByData("user_authentications", "providerId", "nick-1")
	if err != nil {
		t.Fatal(err)
	}
	if stored.GetString("refreshToken") != "refresh-1" {
		t.Fatalf("expected the refresh token to be kept, got %q", stored.GetString("refreshToken"))
	}
}

// An OAuth provider that answers 500 or more is down: the person is told so
// instead of getting a generic error, as in server/middlewares/passport.ts.
// A refusal (4xx) stays a sign-in error.
func TestProviderOutage(t *testing.T) {
	unavailable := "/?notice=provider-unavailable&provider=oidc"
	for _, tc := range []struct {
		name, path string
		status     int
		want       string
	}{
		{"token endpoint down", "/token", http.StatusServiceUnavailable, unavailable},
		{"userinfo endpoint down", "/userinfo", http.StatusBadGateway, unavailable},
		{"token refused", "/token", http.StatusBadRequest, "/?notice=auth-error&description=Failed+to+fetch+the+OAuth2+token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t, auth.Config{})
			e.idp.fail = map[string]int{tc.path: tc.status}
			if loc := e.browser().signIn(ada); loc != tc.want {
				t.Fatalf("redirected to %q, want %q", loc, tc.want)
			}
		})
	}
}

// The first sign-in of a workspace asks for the onboarding collection as the
// new user (provisionFirstCollection in accountProvisioner.ts); signing in
// again does not.
func TestFirstSignInRunsWelcome(t *testing.T) {
	var users []string

	// Welcome runs in the test server's goroutine, where t.Fatal must not
	// be called.
	e := setup(t, auth.Config{Welcome: func(re *core.RequestEvent, token string) error {
		s, err := auth.UserForToken(re.App, auth.Config{}, token, "")
		if err != nil {
			t.Error(err)
			return err
		}
		users = append(users, s.User.GetString("email"))
		return nil
	}})
	e.browser().signIn(ada)
	e.browser().signIn(ada)
	if !slices.Equal(users, []string{"ada@acme.com"}) {
		t.Fatalf("Welcome ran for %v", users)
	}
}

// When cloud hosted the sign-in finishes on the URL setting's host, so
// Welcome gets its request on the new workspace's host, where the API
// accepts the workspace's session.
func TestCloudHostedFirstSignInRunsWelcome(t *testing.T) {
	cfg := auth.Config{CloudHosted: true, URL: "http://app.outline.test"}
	var hosts []string
	cfg.Welcome = func(re *core.RequestEvent, token string) error {
		if _, err := auth.UserForToken(re.App, cfg, token, auth.RequestHost(re)); err != nil {
			t.Errorf("session refused on %s: %v", re.Request.Host, err)
			return err
		}
		hosts = append(hosts, re.Request.Host)
		return nil
	}
	e := setup(t, cfg)
	if loc := e.cloudBrowser().signIn(ada); loc != "http://acme.outline.test/home" {
		t.Fatalf("expected the workspace's home, got %q", loc)
	}
	if !slices.Equal(hosts, []string{"acme.outline.test"}) {
		t.Fatalf("Welcome ran on %v", hosts)
	}
}

// "should create a new user in an existing team": a new or invited user
// gets the onboarding collection only when the workspace has no shared
// collection; a personal collection does not count.
func TestProvisionWelcome(t *testing.T) {
	e := setup(t, auth.Config{})
	signIn := func(sub, email string) *auth.Result {
		t.Helper()
		r, err := auth.Provision(e.app, auth.Config{}, nil, "", auth.Profile{Provider: "oidc", ProviderDisplayName: "SSO",
			ProviderID: "sso.example.com", Subject: sub, Email: email, EmailVerified: true, Name: sub}, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	first := signIn("s-ana", "ana@example.com")
	if !first.Welcome {
		t.Fatal("expected the new workspace to get the onboarding collection")
	}
	if signIn("s-ana", "ana@example.com").Welcome {
		t.Fatal("expected no onboarding collection for a returning user")
	}
	if !signIn("s-ben", "ben@example.com").Welcome {
		t.Fatal("expected a new user of a workspace without collections to get one")
	}

	// An invite that never signed in is a new user too.
	testutil.User(t, e.app, first.Team, "cy@example.com", "member")
	if !signIn("s-cy", "cy@example.com").Welcome {
		t.Fatal("expected an invited user of a workspace without collections to get one")
	}

	testutil.Save(t, e.app, "collections", map[string]any{"teamId": first.Team.Id, "name": "Mine", "ownerId": first.User.Id})
	if !signIn("s-dee", "dee@example.com").Welcome {
		t.Fatal("expected a personal collection not to count")
	}
	testutil.Collection(t, e.app, first.User, "Welcome", "read_write")
	if signIn("s-eve", "eve@example.com").Welcome {
		t.Fatal("expected no onboarding collection once the workspace has one")
	}
}
