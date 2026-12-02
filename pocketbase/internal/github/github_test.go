package github

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const (
	baseURL       = "https://app.outline.test"
	secretKey     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	webhookSecret = "webhook-secret"
)

// fakeGitHub answers GitHub's API from routes keyed by "METHOD path", and
// records the requests.
type fakeGitHub struct {
	mu       sync.Mutex
	routes   map[string]fakeResponse
	requests []string
	headers  []http.Header
}

type fakeResponse struct {
	status int
	body   string
}

func (g *fakeGitHub) RoundTrip(req *http.Request) (*http.Response, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := req.Method + " " + req.URL.Host + req.URL.Path
	if page := req.URL.Query().Get("page"); page != "" && page != "1" {
		key += "?" + page
	}
	g.requests = append(g.requests, key)
	g.headers = append(g.headers, req.Header.Clone())
	res, ok := g.routes[key]
	if !ok {
		res = fakeResponse{http.StatusNotFound, `{"message":"Not Found"}`}
	}
	return &http.Response{StatusCode: res.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(res.body)), Request: req}, nil
}

func (g *fakeGitHub) set(key string, status int, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.routes[key] = fakeResponse{status, body}
}

func (g *fakeGitHub) sent(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, r := range g.requests {
		if r == key {
			n++
		}
	}
	return n
}

type fixture struct {
	app     core.App
	handler http.Handler
	gh      *fakeGitHub
	p       *Plugin
	q       *jobs.Queue
	events  *testutil.Events
	team    *core.Record
	admin   *core.Record
}

func privateKey(t *testing.T) string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return base64.StdEncoding.EncodeToString(pemKey)
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, gh: &fakeGitHub{routes: map[string]fakeResponse{}}, events: &testutil.Events{}}
	deps := service.Deps{
		Auth:      auth.Config{URL: baseURL, SecretKey: secretKey},
		SecretKey: secretKey,
		Content:   &content.Stub{},
		Events:    f.events,
	}.WithDefaults(app)
	events.Register(app, deps.Events, integrations.Audited...)
	f.q = jobs.New(app, jobs.Config{})
	p, err := newPlugin(app, deps, f.q, Config{
		ClientID: "client-id", ClientSecret: "client-secret", AppName: "outline", AppID: "123",
		PrivateKey: privateKey(t), WebhookSecret: webhookSecret,
		Client: &http.Client{Transport: f.gh},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.p = p
	links.Register(app, deps, files.Config{SecretKey: "secret"}, p.UnfurlProvider())
	f.handler = testutil.Handler(t, app)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.gh.set("POST api.github.com/app/installations/1/access_tokens", 201, `{"token":"installation-token","expires_at":"2099-01-01T00:00:00Z"}`)
	return f
}

func (f *fixture) serve(t *testing.T, req *http.Request) testutil.Response {
	t.Helper()
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	res := testutil.Response{ResponseRecorder: rec}
	_ = json.Unmarshal(rec.Body.Bytes(), &res.JSON)
	return res
}

// callback calls github.callback as user with the nonce cookie, when set.
func (f *fixture) callback(t *testing.T, user *core.Record, query url.Values, nonce string) testutil.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/github.callback?"+query.Encode(), nil)
	if user != nil {
		req.Header.Set("Authorization", "Bearer "+testutil.Session(t, f.app, user))
	}
	if nonce != "" {
		req.AddCookie(&http.Cookie{Name: nonceCookie, Value: nonce})
	}
	return f.serve(t, req)
}

func installQuery(teamID string, state map[string]any) url.Values {
	if state == nil {
		state = map[string]any{"teamId": teamID, "nonce": "nonce"}
	}
	raw, _ := json.Marshal(state)
	return url.Values{"state": {string(raw)}, "code": {"123"}, "setup_action": {"install"}, "installation_id": {"1"}}
}

func count(t *testing.T, app core.App, collection string, where dbx.Expression) int {
	t.Helper()
	var n int
	if err := app.DB().Select("count(*)").From(collection).Where(where).Row(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *fixture) githubIntegrations(t *testing.T) int {
	return count(t, f.app, integrations.Collection, dbx.HashExp{"teamId": f.team.Id, "service": Service})
}

// userInstallations makes the user's token and installations.
func (f *fixture) userInstallations(installations string) {
	f.gh.set("POST github.com/login/oauth/access_token", 200, `{"access_token":"user-token"}`)
	f.gh.set("GET api.github.com/user/installations", 200, `{"total_count":1,"installations":`+installations+`}`)
}

// Mirrors plugins/github/server/api/github.test.ts (#github.callback).
func TestCallback(t *testing.T) {
	f := setup(t)

	// should reject an installation the user cannot manage
	f.userInstallations(`[{"id":1,"permissions":{"issues":"read"},"account":null}]`)
	res := f.callback(t, f.admin, installQuery(f.team.Id, nil), "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); !strings.Contains(loc, "error=denied") {
		t.Errorf("redirected to %s", loc)
	}
	if n := f.githubIntegrations(t); n != 0 {
		t.Errorf("integrations = %d", n)
	}

	// should reject callback when state cookie is missing
	member := testutil.User(t, f.app, f.team, "member@acme.test", "member")
	res = f.callback(t, member, installQuery(f.team.Id, map[string]any{"teamId": f.team.Id, "nonce": "state-nonce"}), "").Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "state_mismatch" || res.JSON["message"] != "OAuth state cookie was missing" {
		t.Errorf("missing cookie: %v", res.JSON)
	}

	// should reject callback when state nonce does not match cookie
	res = f.callback(t, member, installQuery(f.team.Id, map[string]any{"teamId": f.team.Id, "nonce": "attacker-nonce"}), "cookie-nonce").Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "state_mismatch" || res.JSON["message"] != "State returned in OAuth flow did not match" {
		t.Errorf("nonce mismatch: %v", res.JSON)
	}

	// should reject callback when nonce is missing from state
	res = f.callback(t, member, installQuery(f.team.Id, map[string]any{"teamId": f.team.Id}), "cookie-nonce").Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "state_mismatch" || res.JSON["message"] != "State returned in OAuth flow was missing" {
		t.Errorf("nonce missing: %v", res.JSON)
	}

	// should fail when state is not valid JSON
	q := installQuery(f.team.Id, nil)
	q.Set("state", "bad")
	f.callback(t, member, q, "").Expect(t, http.StatusBadRequest)

	// should not allow a member or a viewer to create an integration
	viewer := testutil.User(t, f.app, f.team, "viewer@acme.test", "viewer")
	for _, u := range []*core.Record{member, viewer} {
		f.callback(t, u, installQuery(f.team.Id, nil), "nonce").Expect(t, http.StatusForbidden)
	}
}

func TestCallbackValidation(t *testing.T) {
	f := setup(t)
	for _, tc := range []struct {
		query url.Values
		msg   string
	}{
		{url.Values{"state": {"{}"}, "setup_action": {"install"}, "installation_id": {"1"}}, "query: one of code or error is required"},
		{url.Values{"state": {"{}"}, "code": {"1"}, "error": {"x"}, "setup_action": {"install"}, "installation_id": {"1"}}, "query: code and error cannot both be present"},
		{url.Values{"state": {"{}"}, "code": {"1"}, "setup_action": {"install"}}, "query: installation_id is required for installation"},
		{url.Values{"state": {"{}"}, "code": {"1"}, "setup_action": {"other"}}, `query.setup_action: Invalid option: expected one of "install"|"request"`},
		{url.Values{"code": {"1"}, "setup_action": {"install"}, "installation_id": {"1"}}, "query.state: Invalid input: expected string, received undefined"},
	} {
		res := f.callback(t, f.admin, tc.query, "").Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != tc.msg {
			t.Errorf("%v: %v, want %q", tc.query, res.JSON["message"], tc.msg)
		}
	}

	// An error from GitHub, and an installation an owner must approve,
	// return to the settings page.
	res := f.callback(t, f.admin, url.Values{"state": {"{}"}, "error": {"access_denied"}, "setup_action": {"install"}, "installation_id": {"1"}}, "").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath+"?error=access_denied" {
		t.Errorf("error redirected to %s", loc)
	}
	res = f.callback(t, f.admin, url.Values{"state": {"{}"}, "code": {"1"}, "setup_action": {"request"}}, "").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath+"?install_request=true" {
		t.Errorf("request redirected to %s", loc)
	}

	// Without a session the user is sent to their workspace.
	res = f.callback(t, nil, installQuery(f.team.Id, nil), "nonce").Expect(t, http.StatusOK)
	if body := res.Body.String(); !strings.Contains(body, baseURL+"/api/github.callback?code=123") {
		t.Errorf("apex redirect: %s", body)
	}
}

func TestCallbackInstalls(t *testing.T) {
	f := setup(t)
	f.userInstallations(`[{"id":1,"target_type":"Organization","account":{"id":2,"login":"acme","avatar_url":"https://avatars.test/2"},"permissions":{"members":"read","issues":"read","metadata":"read"}}]`)
	f.gh.set("GET api.github.com/user/memberships/orgs/acme", 200, `{"state":"active","role":"admin"}`)

	res := f.callback(t, f.admin, installQuery(f.team.Id, nil), "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath {
		t.Fatalf("redirected to %s", loc)
	}
	rec, err := f.app.FindFirstRecordByFilter(integrations.Collection, "teamId = {:team} && service = 'github'", dbx.Params{"team": f.team.Id})
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	_ = rec.UnmarshalJSONField("settings", &s)
	want := `{"github":{"installation":{"account":{"avatarUrl":"https://avatars.test/2","id":2,"name":"acme"},"id":1}}}`
	if got, _ := json.Marshal(s); string(got) != want {
		t.Errorf("settings = %s, want %s", got, want)
	}
	if rec.GetString("type") != "embed" || rec.GetString("userId") != f.admin.Id {
		t.Errorf("integration = %v", rec)
	}
	authn, err := f.app.FindRecordById(integrations.AuthenticationsCollection, rec.GetString("authenticationId"))
	if err != nil {
		t.Fatal(err)
	}
	if got := authn.GetString("scopes"); got != `["issues:read","members:read","metadata:read"]` || authn.GetString("token") != "" {
		t.Errorf("authentication scopes %s, token %q", got, authn.GetString("token"))
	}
	if !f.events.Has("integrations.create") {
		t.Error("integrations.create was not published")
	}

	// The code is exchanged with the client credentials.
	if f.gh.sent("POST github.com/login/oauth/access_token") != 1 {
		t.Errorf("requests %v", f.gh.requests)
	}
}

// Mirrors plugins/github/server/github.test.ts (GitHub.canManageInstallation).
func TestCanManageInstallation(t *testing.T) {
	f := setup(t)
	build := func(targetType string, permissions map[string]string) *installation {
		i := &installation{ID: 1, TargetType: targetType, Permissions: permissions}
		i.Account = &account{ID: 100, Login: "acme"}
		return i
	}
	members := map[string]string{"members": "read"}
	for _, tc := range []struct {
		name       string
		inst       *installation
		user       string
		membership fakeResponse
		want       string
	}{
		{"should allow the owner of a personal account", build("User", nil), `{"id":100}`, fakeResponse{}, accessAllowed},
		{"should deny another user on a personal account", build("User", nil), `{"id":200}`, fakeResponse{}, accessDenied},
		{"should allow an active organization admin", build("Organization", members), "", fakeResponse{200, `{"state":"active","role":"admin"}`}, accessAllowed},
		{"should deny an organization member who is not an admin", build("Organization", members), "", fakeResponse{200, `{"state":"active","role":"member"}`}, accessDenied},
		{"should deny a pending organization admin", build("Organization", members), "", fakeResponse{200, `{"state":"pending","role":"admin"}`}, accessDenied},
		{"should deny a user outside the organization", build("Organization", members), "", fakeResponse{404, `{"message":"Not Found"}`}, accessDenied},
		{"should report a missing members permission", build("Organization", nil), "", fakeResponse{200, `{"state":"active","role":"admin"}`}, accessMissingPermission},
		{"should deny an installation on an enterprise", build("Enterprise", nil), "", fakeResponse{}, accessDenied},
	} {
		if tc.user != "" {
			f.gh.set("GET api.github.com/user", 200, tc.user)
		}
		if tc.membership.status != 0 {
			f.gh.set("GET api.github.com/user/memberships/orgs/acme", tc.membership.status, tc.membership.body)
		}
		got, err := f.p.canManageInstallation(context.Background(), "token", tc.inst)
		if err != nil || got != tc.want {
			t.Errorf("%s: %q %v, want %q", tc.name, got, err, tc.want)
		}
	}

	// Other errors fail.
	f.gh.set("GET api.github.com/user/memberships/orgs/acme", 500, `{"message":"boom"}`)
	if _, err := f.p.canManageInstallation(context.Background(), "token", build("Organization", members)); err == nil {
		t.Error("a server error was not returned")
	}
}

// integration saves a GitHub integration for an installation on the owner's
// account.
func (f *fixture) integration(t *testing.T, installationID int64, owner, sources string) *core.Record {
	t.Helper()
	authn := testutil.Save(t, f.app, integrations.AuthenticationsCollection, map[string]any{"service": Service, "teamId": f.team.Id, "scopes": []string{"issues:read"}})
	data := map[string]any{
		"service": Service, "type": "embed", "teamId": f.team.Id, "userId": f.admin.Id, "authenticationId": authn.Id,
		"settings": map[string]any{"github": map[string]any{"installation": map[string]any{"id": installationID, "account": map[string]any{"id": 2, "name": owner}}}},
	}
	if sources != "" {
		data["issueSources"] = json.RawMessage(sources)
	}
	return testutil.Save(t, f.app, integrations.Collection, data)
}

func sign(body string) string {
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWebhooks(t *testing.T) {
	f := setup(t)
	post := func(body, signature string) testutil.Response {
		req := httptest.NewRequest(http.MethodPost, "/api/github.webhooks", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GitHub-Event", "repository")
		req.Header.Set("X-GitHub-Delivery", "delivery-1")
		if signature != "" {
			req.Header.Set("X-Hub-Signature-256", signature)
		}
		return f.serve(t, req)
	}
	body := `{"action":"renamed","installation":{"id":1},"repository":{"id":10,"name":"renamed"}}`

	// Unsigned and wrongly signed deliveries are refused.
	if res := post(body, "").Expect(t, http.StatusUnauthorized); res.Body.String() != "Missing signature header" {
		t.Errorf("unsigned: %q", res.Body.String())
	}
	if res := post(body, sign(body+" ")).Expect(t, http.StatusUnauthorized); res.Body.String() != "Invalid signature" {
		t.Errorf("wrong signature: %q", res.Body.String())
	}

	// A signed delivery is queued once.
	post(body, sign(body)).Expect(t, http.StatusAccepted)
	post(body, sign(body)).Expect(t, http.StatusAccepted)
	if n := count(t, f.app, "_jobs", dbx.HashExp{"name": "GitHubWebhookTask"}); n != 1 {
		t.Errorf("queued %d jobs, want 1", n)
	}

	// Events the task ignores are accepted, not queued.
	push := `{"ref":"refs/heads/main"}`
	req := httptest.NewRequest(http.MethodPost, "/api/github.webhooks", strings.NewReader(push))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", sign(push))
	f.serve(t, req).Expect(t, http.StatusAccepted)
	if n := count(t, f.app, "_jobs", dbx.HashExp{"name": "GitHubWebhookTask"}); n != 1 {
		t.Errorf("queued %d jobs after a push, want 1", n)
	}
}

func (f *fixture) sources(t *testing.T, id string) string {
	t.Helper()
	rec, err := f.app.FindRecordById(integrations.Collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec.GetString("issueSources")
}

func TestWebhookTask(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	repo := func(id, name string) string {
		return `{"id":"` + id + `","name":"` + name + `","owner":{"id":"2","name":"acme"},"service":"github"}`
	}
	i := f.integration(t, 1, "acme", "["+repo("10", "api")+"]")
	handle := func(event, payload string) {
		t.Helper()
		if err := f.p.handleWebhook(ctx, f.app, webhookProps{Event: event, Payload: json.RawMessage(payload)}); err != nil {
			t.Fatal(err)
		}
	}

	// A renamed repository renames its source.
	handle("repository", `{"action":"renamed","installation":{"id":1},"repository":{"id":10,"name":"backend"}}`)
	if got := f.sources(t, i.Id); got != "["+repo("10", "backend")+"]" {
		t.Errorf("renamed: %s", got)
	}

	// Repositories given to and taken from the installation.
	handle("installation_repositories", `{"action":"added","installation":{"id":1,"account":{"id":2,"login":"acme"}},"repositories_added":[{"id":11,"name":"web"}]}`)
	if got := f.sources(t, i.Id); got != "["+repo("10", "backend")+","+repo("11", "web")+"]" {
		t.Errorf("added: %s", got)
	}
	handle("installation_repositories", `{"action":"removed","installation":{"id":1,"account":{"id":2,"login":"acme"}},"repositories_removed":[{"id":10,"name":"backend"}]}`)
	if got := f.sources(t, i.Id); got != "["+repo("11", "web")+"]" {
		t.Errorf("removed: %s", got)
	}

	// Accepted permissions refresh the sources and the scopes.
	f.gh.set("GET api.github.com/installation/repositories", 200, `{"total_count":1,"repositories":[{"id":12,"name":"docs","owner":{"id":2,"login":"acme"}}]}`)
	f.gh.set("GET api.github.com/app/installations/1", 200, `{"id":1,"permissions":{"issues":"write","metadata":"read"}}`)
	handle("installation", `{"action":"new_permissions_accepted","installation":{"id":1}}`)
	if got := f.sources(t, i.Id); got != "["+repo("12", "docs")+"]" {
		t.Errorf("accepted: %s", got)
	}
	authn, _ := f.app.FindRecordById(integrations.AuthenticationsCollection, i.GetString("authenticationId"))
	if got := authn.GetString("scopes"); got != `["issues:write","metadata:read"]` {
		t.Errorf("scopes %s", got)
	}

	// Events of other installations, or without an action, change nothing.
	handle("repository", `{"action":"renamed","installation":{"id":99},"repository":{"id":12,"name":"x"}}`)
	handle("repository", `{"installation":{"id":1},"repository":{"id":12,"name":"x"}}`)
	if got := f.sources(t, i.Id); got != "["+repo("12", "docs")+"]" {
		t.Errorf("unrelated events changed the sources: %s", got)
	}
}

func TestIntegrationProcessors(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	plugin := f.p.Integrations()

	// fetchSources reads every page of the installation's repositories.
	var page []string
	for n := range 100 {
		page = append(page, `{"id":`+strconv.Itoa(n)+`,"name":"r`+strconv.Itoa(n)+`","owner":{"id":2,"login":"acme"}}`)
	}
	f.gh.set("GET api.github.com/installation/repositories", 200, `{"repositories":[`+strings.Join(page, ",")+`]}`)
	f.gh.set("GET api.github.com/installation/repositories?2", 200, `{"repositories":[{"id":100,"name":"last","owner":{"id":2,"login":"acme"}}]}`)
	i := f.integration(t, 1, "acme", "")
	sources, err := plugin.FetchSources(ctx, f.app, i)
	if err != nil || len(sources) != 101 || sources[100].Name != "last" || sources[0].Owner.Name != "acme" {
		t.Fatalf("sources %d %v", len(sources), err)
	}

	// The token of an installation is reused.
	if n := f.gh.sent("POST api.github.com/app/installations/1/access_tokens"); n != 1 {
		t.Errorf("token requests = %d", n)
	}
	if got := f.gh.headers[len(f.gh.headers)-1].Get("Authorization"); got != "Bearer installation-token" {
		t.Errorf("authorization %q", got)
	}

	// Uninstalling removes the app with the app's own token.
	f.gh.set("DELETE api.github.com/app/installations/1", 204, "")
	if err := plugin.Uninstall(ctx, f.app, i); err != nil {
		t.Fatal(err)
	}
	if f.gh.sent("DELETE api.github.com/app/installations/1") != 1 {
		t.Error("the app was not uninstalled")
	}
	last := f.gh.headers[len(f.gh.headers)-1].Get("Authorization")
	if !strings.HasPrefix(last, "Bearer ey") {
		t.Errorf("uninstall authorization %q", last)
	}

	// An installation already removed on GitHub does not stop the
	// integration from being destroyed, but other errors do.
	gone := f.integration(t, 2, "acme", "")
	if err := plugin.Uninstall(ctx, f.app, gone); err != nil {
		t.Errorf("uninstalling a removed installation: %v", err)
	}
	f.gh.set("DELETE api.github.com/app/installations/2", 500, `{"message":"boom"}`)
	if err := plugin.Uninstall(ctx, f.app, gone); err == nil {
		t.Error("a server error was not returned")
	}
}

func TestWebhookTaskEdgeCases(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	repo := func(id, name string) string {
		return `{"id":"` + id + `","name":"` + name + `","owner":{"id":"2","name":"acme"},"service":"github"}`
	}
	i := f.integration(t, 1, "acme", "["+repo("10", "api")+"]")

	// A repository the sources already list is not added again.
	err := f.p.handleWebhook(ctx, f.app, webhookProps{Event: "installation_repositories", Payload: json.RawMessage(
		`{"action":"added","installation":{"id":1,"account":{"id":2,"login":"acme"}},"repositories_added":[{"id":10,"name":"api"},{"id":11,"name":"web"}]}`,
	)})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.sources(t, i.Id); got != "["+repo("10", "api")+","+repo("11", "web")+"]" {
		t.Errorf("added: %s", got)
	}

	// Accepted permissions use a new installation token.
	f.gh.set("GET api.github.com/installation/repositories", 200, `{"repositories":[]}`)
	f.gh.set("GET api.github.com/app/installations/1", 200, `{"id":1,"permissions":{"issues":"write"}}`)
	for range 2 {
		if err := f.p.handleWebhook(ctx, f.app, webhookProps{Event: "installation", Payload: json.RawMessage(`{"action":"new_permissions_accepted","installation":{"id":1}}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.gh.sent("POST api.github.com/app/installations/1/access_tokens"); n != 2 {
		t.Errorf("token requests = %d, want 2", n)
	}
	if got := f.sources(t, i.Id); got != "[]" {
		t.Errorf("accepted: %s", got)
	}

	// An installation with no repositories has its empty sources stored.
	empty := f.integration(t, 1, "acme", "")
	if err := integrations.UpdateIssueSources(f.app, empty.Id, func([]integrations.IssueSource) []integrations.IssueSource {
		return []integrations.IssueSource{}
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.sources(t, empty.Id); got != "[]" {
		t.Errorf("empty sources: %q", got)
	}

	// A body that is JSON but not an object is refused.
	for _, body := range []string{`[]`, `"x"`, `null`} {
		req := httptest.NewRequest(http.MethodPost, "/api/github.webhooks", strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", "repository")
		req.Header.Set("X-Hub-Signature-256", sign(body))
		f.serve(t, req).Expect(t, http.StatusBadRequest)
	}
}

func TestCallbackInstallationIDs(t *testing.T) {
	for _, tc := range []struct {
		value string
		valid bool
	}{
		{"1", true}, {"1.0", true}, {"1e0", true}, {"NaN", false}, {"Inf", false}, {"abc", false},
	} {
		if got := isNumber(tc.value); got != tc.valid {
			t.Errorf("isNumber(%q) = %v", tc.value, got)
		}
	}

	// An installation id written as a decimal still names the installation.
	f := setup(t)
	f.userInstallations(`[{"id":1,"target_type":"User","account":{"id":2,"login":"acme"},"permissions":{"issues":"read"}}]`)
	f.gh.set("GET api.github.com/user", 200, `{"id":2}`)
	q := installQuery(f.team.Id, nil)
	q.Set("installation_id", "1.0")
	res := f.callback(t, f.admin, q, "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath {
		t.Fatalf("redirected to %s", loc)
	}
	rec, err := f.app.FindFirstRecordByFilter(integrations.Collection, "teamId = {:team} && service = 'github'", dbx.Params{"team": f.team.Id})
	if err != nil {
		t.Fatal(err)
	}
	if installationID(rec) != 1 {
		t.Errorf("installation id %d", installationID(rec))
	}
}
