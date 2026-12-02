package gitlab

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const (
	baseURL   = "https://app.outline.test"
	secretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	selfHost  = "https://git.example.com"
)

// fakeGitLab answers GitLab's API from routes keyed by "METHOD host/path",
// the path as sent, and records the requests.
type fakeGitLab struct {
	mu       sync.Mutex
	routes   map[string]fakeResponse
	requests []*http.Request
	bodies   []string
}

type fakeResponse struct {
	status int
	body   string
	header http.Header
}

func (g *fakeGitLab) RoundTrip(req *http.Request) (*http.Response, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	body := ""
	if req.Body != nil {
		raw, _ := io.ReadAll(req.Body)
		body = string(raw)
	}
	g.requests = append(g.requests, req)
	g.bodies = append(g.bodies, body)
	key := req.Method + " " + req.URL.Host + req.URL.EscapedPath()
	if page := req.URL.Query().Get("page"); page != "" {
		key += "?page=" + page
	}
	res, ok := g.routes[key]
	if !ok {
		res = fakeResponse{status: http.StatusNotFound, body: `{"message":"404 Not Found"}`}
	}
	header := res.header
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: res.status, Header: header, Body: io.NopCloser(strings.NewReader(res.body)), Request: req}, nil
}

func (g *fakeGitLab) set(key string, status int, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.routes[key] = fakeResponse{status: status, body: body}
}

// last is the last request to the key, with its body, or nil.
func (g *fakeGitLab) last(key string) (*http.Request, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := len(g.requests) - 1; i >= 0; i-- {
		r := g.requests[i]
		if r.Method+" "+r.URL.Host+r.URL.EscapedPath() == key {
			return r, g.bodies[i]
		}
	}
	return nil, ""
}

type fixture struct {
	app     core.App
	handler http.Handler
	gl      *fakeGitLab
	p       *Plugin
	events  *testutil.Events
	team    *core.Record
	admin   *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, gl: &fakeGitLab{routes: map[string]fakeResponse{}}, events: &testutil.Events{}}
	deps := service.Deps{
		Auth:      auth.Config{URL: baseURL, SecretKey: secretKey},
		SecretKey: secretKey,
		Content:   &content.Stub{},
		Events:    f.events,
	}.WithDefaults(app)
	events.Register(app, deps.Events, integrations.Audited...)
	q := jobs.New(app, jobs.Config{})
	f.p = Register(app, deps, q, Config{ClientID: "env-id", ClientSecret: "env-secret", Client: &http.Client{Transport: f.gl}})
	links.Register(app, deps, files.Config{SecretKey: "secret"}, f.p.UnfurlProvider())
	f.handler = testutil.Handler(t, app)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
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

// integration saves a GitLab integration of the admin on the instance
// (gitlab.com when empty), with a token that expires at expires.
func (f *fixture) integration(t *testing.T, instance string, expires time.Time, extra map[string]any) (*core.Record, *core.Record) {
	t.Helper()
	exp, _ := types.ParseDateTime(expires)
	authn, err := integrations.SaveAuthentication(f.app, secretKey, map[string]any{
		"service": Service, "userId": f.admin.Id, "teamId": f.team.Id, "clientId": "client-id", "clientSecret": "client-secret",
		"token": "token", "refreshToken": "refresh", "expiresAt": exp, "scopes": []string{"read_api"},
	})
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{
		"service": Service, "type": policy.IntegrationTypeEmbed, "teamId": f.team.Id, "userId": f.admin.Id, "authenticationId": authn.Id,
		"settings": map[string]any{"gitlab": map[string]any{"url": instance}},
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, integrations.Collection, data), authn
}

func count(t *testing.T, app core.App, collection string, where dbx.Expression) int {
	t.Helper()
	var n int
	if err := app.DB().Select("count(*)").From(collection).Where(where).Row(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Mirrors plugins/gitlab/server/gitlab.test.ts (getIssue).
func TestGetIssue(t *testing.T) {
	f := setup(t)
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo/issues", 200, `[{"iid":12,"title":"Fix it","description":"Details","web_url":"x","state":"opened","labels":[{"name":"bug","color":"#ff0000"}],"created_at":"2026-01-01T00:00:00Z"}]`)
	got, err := f.p.gl.issue(context.Background(), selfHost, "token", "group/repo", 12)
	if err != nil || got.Title != "Fix it" {
		t.Fatalf("issue %+v %v", got, err)
	}
	req, _ := f.gl.last("GET git.example.com/api/v4/projects/group%2Frepo/issues")
	if req.URL.Query().Get("iids[]") != "12" || req.Header.Get("Authorization") != "Bearer token" {
		t.Errorf("request %s %v", req.URL, req.Header)
	}

	// An issue that is not there fails.
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo/issues", 200, `[]`)
	if _, err := f.p.gl.issue(context.Background(), selfHost, "token", "group/repo", 12); err == nil || err.Error() != "Issue 12 not found in project group/repo" {
		t.Errorf("missing issue: %v", err)
	}
}

// Mirrors gitlab.test.ts (getProjects), through fetchSources.
func TestFetchSources(t *testing.T) {
	f := setup(t)
	f.gl.routes["GET gitlab.com/api/v4/projects?page=1"] = fakeResponse{status: 200, header: http.Header{"X-Next-Page": {"2"}},
		body: `[{"id":1,"name":"project-1","namespace":{"id":1,"full_path":"group"}}]`}
	f.gl.set("GET gitlab.com/api/v4/projects?page=2", 200, `[{"id":2,"name":"project-2","namespace":{"id":1,"full_path":"group"}}]`)
	i, _ := f.integration(t, "", time.Now().Add(time.Hour), nil)
	sources, err := f.p.Integrations().FetchSources(context.Background(), f.app, i)
	if err != nil || len(sources) != 2 || sources[1].Name != "project-2" || sources[0].Owner != (integrations.Owner{ID: "1", Name: "group"}) || sources[0].Service != Service {
		t.Fatalf("sources %+v %v", sources, err)
	}
	req, _ := f.gl.last("GET gitlab.com/api/v4/projects")
	if q := req.URL.Query(); q.Get("min_access_level") != "40" || q.Get("per_page") != "100" || req.Header.Get("Authorization") != "Bearer token" {
		t.Errorf("request %s", req.URL)
	}

	// A failure leaves no sources.
	f.gl.set("GET gitlab.com/api/v4/projects?page=1", 500, `{}`)
	if sources, err := f.p.Integrations().FetchSources(context.Background(), f.app, i); err != nil || len(sources) != 0 {
		t.Errorf("failed sources %+v %v", sources, err)
	}
}

// Mirrors gitlab.test.ts (unfurl), plus each kind of resource.
func TestUnfurl(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	actor := policy.NewActor(f.admin, f.team)
	unfurl := func(url string) (links.Unfurl, error) { return f.p.unfurl(ctx, f.app, url, actor) }

	// Without an integration nothing unfurls.
	if u, err := unfurl(selfHost + "/group/repo/-/merge_requests/5"); u != nil || err != nil {
		t.Fatalf("unfurled without an integration: %v %v", u, err)
	}

	// should refresh an expired token and use the new token
	_, authn := f.integration(t, selfHost, time.Now().Add(-time.Hour), nil)
	f.gl.set("POST git.example.com/oauth/token", 200, `{"access_token":"new-token","token_type":"Bearer","expires_in":7200,"refresh_token":"new-refresh","scope":"read_api read_user","created_at":0}`)
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo/merge_requests/5", 200, `{"iid":5,"title":"Change","web_url":"`+selfHost+`/group/repo/-/merge_requests/5","state":"opened","author":{"id":7,"username":"octo","avatar_url":"https://a.test/a.png"},"draft":true,"created_at":"2026-01-01T00:00:00Z"}`)
	u, err := unfurl(selfHost + "/group/repo/-/merge_requests/5")
	if err != nil || u["title"] != "Change" || u["id"] != "!5" || u["description"] != "" {
		t.Fatalf("merge request %v %v", u, err)
	}
	if state := u["state"].(map[string]any); state["name"] != "opened" || state["color"] != "#848d97" || state["draft"] != true {
		t.Errorf("draft state %v", state)
	}
	_, body := f.gl.last("POST git.example.com/oauth/token")
	var tokenReq map[string]string
	_ = json.Unmarshal([]byte(body), &tokenReq)
	if tokenReq["grant_type"] != "refresh_token" || tokenReq["refresh_token"] != "refresh" || tokenReq["client_id"] != "client-id" || tokenReq["client_secret"] != "client-secret" || tokenReq["redirect_uri"] != baseURL+"/api/gitlab.callback" {
		t.Errorf("token request %v", tokenReq)
	}
	req, _ := f.gl.last("GET git.example.com/api/v4/projects/group%2Frepo/merge_requests/5")
	if got := req.Header.Get("Authorization"); got != "Bearer new-token" {
		t.Errorf("authorization %q", got)
	}
	rec, _ := f.app.FindRecordById(integrations.AuthenticationsCollection, authn.Id)
	stored, _ := integrations.LoadAuthentication(rec, secretKey)
	if stored.Token != "new-token" || stored.RefreshToken != "new-refresh" || !rec.GetDateTime("expiresAt").Time().After(time.Now().Add(time.Hour)) {
		t.Errorf("stored %+v %v", stored, rec.GetDateTime("expiresAt"))
	}

	// A token that does not expire soon is not refreshed.
	f.gl.set("POST git.example.com/oauth/token", 500, `{}`)
	if _, err := unfurl(selfHost + "/group/repo/-/merge_requests/5"); err != nil {
		t.Fatal(err)
	}

	// A merged merge request.
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo/merge_requests/5", 200, `{"iid":5,"title":"Change","description":"<!-- x -->Done","web_url":"w","state":"merged","merged_at":"2026-01-02T00:00:00Z","author":{"id":7,"username":"octo"},"created_at":"2026-01-01T00:00:00Z"}`)
	u, _ = unfurl(selfHost + "/group/repo/-/merge_requests/5")
	if state := u["state"].(map[string]any); state["name"] != "merged" || state["color"] != "#8250df" || u["description"] != "Done" {
		t.Errorf("merged %v", u)
	}

	// An issue, with its labels.
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo/issues", 200, `[{"iid":12,"title":"Bug","description":"It breaks","web_url":"w","state":"closed","author":{"id":7,"username":"octo","avatar_url":"a"},"labels":[{"name":"bug","color":"#ff0000"}],"created_at":"c"}]`)
	u, err = unfurl(selfHost + "/group/repo/-/issues/12")
	if err != nil || u["type"] != "issue" || u["id"] != "#12" || *(u["description"].(*string)) != "It breaks" {
		t.Fatalf("issue %v %v", u, err)
	}
	if labels := u["labels"].([]map[string]any); len(labels) != 1 || labels[0]["color"] != "#ff0000" {
		t.Errorf("labels %v", labels)
	}
	if state := u["state"].(map[string]any); state["color"] != "#f85149" {
		t.Errorf("closed state %v", state)
	}

	// An epic of a group, whose labels have no color.
	f.gl.set("GET git.example.com/api/v4/groups/org%2Fsub/epics/3", 200, `{"iid":3,"title":"Epic","web_url":"w","state":"opened","labels":["roadmap"],"created_at":"c"}`)
	u, err = unfurl(selfHost + "/groups/org/sub/-/epics/3")
	if err != nil || u["title"] != "Epic" || u["labels"].([]map[string]any)[0]["color"] != defaultLabelColor {
		t.Fatalf("epic %v %v", u, err)
	}
	if author := u["author"].(map[string]any); author["name"] != "" {
		t.Errorf("epic author %v", author)
	}

	// should unfurl a project without progress when statistics fail
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo", 200, `{"id":1,"name":"repo","web_url":"`+selfHost+`/group/repo","visibility":"public","created_at":"2026-01-01T00:00:00Z"}`)
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo/issues_statistics", 500, `{}`)
	u, err = unfurl(selfHost + "/group/repo")
	if err != nil || u["name"] != "repo" || u["color"] != "#a972cc" || u["lead"] != nil {
		t.Fatalf("project %v %v", u, err)
	}
	if _, ok := u["progress"]; ok {
		t.Errorf("progress without statistics: %v", u["progress"])
	}
	if state := u["state"].(map[string]any); state["name"] != "Public" || state["type"] != "public" {
		t.Errorf("project state %v", state)
	}

	// With statistics, the share of closed issues.
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo/issues_statistics", 200, `{"statistics":{"counts":{"opened":1,"closed":3}}}`)
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo", 200, `{"id":1,"name":"repo","web_url":"w","owner":{"name":"Ana"},"topics":["go"],"created_at":"c"}`)
	u, _ = unfurl(selfHost + "/group/repo")
	if u["progress"] != 0.75 || u["lead"].(map[string]any)["name"] != "Ana" || u["state"].(map[string]any)["name"] != "Private" || len(u["labels"].([]map[string]any)) != 1 {
		t.Errorf("project with statistics %v", u)
	}

	// should not return the response body of a failed request
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo/merge_requests/5", 500, `{"message":"secret"}`)
	_, err = unfurl(selfHost + "/group/repo/-/merge_requests/5")
	var unfurlErr *links.UnfurlError
	if !asUnfurlError(err, &unfurlErr) || unfurlErr.Message != "Error while requesting /projects/group%2Frepo/merge_requests/5 from GitLab; status: 500" {
		t.Errorf("failed request: %v", err)
	}

	// URLs of other hosts, and of no resource, are not unfurled.
	for _, raw := range []string{"https://gitlab.com/group/repo/-/issues/1", selfHost + "/explore/projects"} {
		if u, err := unfurl(raw); u != nil || err != nil {
			t.Errorf("unfurled %s: %v %v", raw, u, err)
		}
	}

	// Through urls.unfurl.
	f.gl.set("GET git.example.com/api/v4/projects/group%2Frepo/merge_requests/6", 200, `{"iid":6,"title":"Six","web_url":"w","state":"opened","author":{"id":7,"username":"octo"},"created_at":"c"}`)
	req = httptest.NewRequest(http.MethodPost, "/api/urls.unfurl", strings.NewReader(`{"url":"`+selfHost+`/group/repo/-/merge_requests/6"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testutil.Session(t, f.app, f.admin))
	res := f.serve(t, req).Expect(t, http.StatusOK)
	if res.JSON["title"] != "Six" || res.JSON["type"] != "pull" {
		t.Errorf("urls.unfurl %v", res.JSON)
	}
}

func asUnfurlError(err error, target **links.UnfurlError) bool {
	e, ok := err.(*links.UnfurlError)
	*target = e
	return ok
}

// callback calls gitlab.callback as user with the nonce cookie, when set.
func (f *fixture) callback(t *testing.T, user *core.Record, query url.Values, nonce string) testutil.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/gitlab.callback?"+query.Encode(), nil)
	if user != nil {
		req.Header.Set("Authorization", "Bearer "+testutil.Session(t, f.app, user))
	}
	if nonce != "" {
		req.AddCookie(&http.Cookie{Name: nonceCookie, Value: nonce})
	}
	return f.serve(t, req)
}

func callbackQuery(state map[string]any) url.Values {
	raw, _ := json.Marshal(state)
	return url.Values{"state": {string(raw)}, "code": {"123"}}
}

// Mirrors plugins/gitlab/server/api/gitlab.test.ts (#gitlab.callback).
func TestCallback(t *testing.T) {
	f := setup(t)
	member := testutil.User(t, f.app, f.team, "member@acme.test", "member")

	// should reject callback when state nonce does not match cookie
	res := f.callback(t, member, callbackQuery(map[string]any{"teamId": f.team.Id, "nonce": "attacker-nonce"}), "cookie-nonce").Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "state_mismatch" {
		t.Errorf("nonce mismatch: %v", res.JSON)
	}

	// should reject callback when nonce is missing from state
	f.callback(t, member, callbackQuery(map[string]any{"teamId": f.team.Id}), "cookie-nonce").Expect(t, http.StatusBadRequest)

	// should fail when state is not valid JSON
	f.callback(t, member, url.Values{"state": {"bad"}, "code": {"123"}}, "").Expect(t, http.StatusBadRequest)

	// should not allow a member or a viewer to create an integration
	viewer := testutil.User(t, f.app, f.team, "viewer@acme.test", "viewer")
	for _, u := range []*core.Record{member, viewer} {
		f.callback(t, u, callbackQuery(map[string]any{"teamId": f.team.Id, "nonce": "nonce"}), "nonce").Expect(t, http.StatusForbidden)
	}

	// The schema wants a state, and a code or an error.
	res = f.callback(t, f.admin, url.Values{"state": {"{}"}}, "").Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "query: one of code or error is required" {
		t.Errorf("no code: %v", res.JSON)
	}
	f.callback(t, f.admin, url.Values{"code": {"1"}}, "").Expect(t, http.StatusBadRequest)

	// An error from GitLab goes to the settings page.
	res = f.callback(t, f.admin, url.Values{"state": {"{}"}, "error": {"access_denied"}}, "").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath+"?error=access_denied" {
		t.Errorf("error redirect %s", loc)
	}
}

// installed is the settings.gitlab of the team's integration.
func (f *fixture) installed(t *testing.T, id string) settings {
	t.Helper()
	rec, err := f.app.FindRecordById(integrations.Collection, id)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		GitLab settings `json:"gitlab"`
	}
	_ = rec.UnmarshalJSONField("settings", &s)
	return s.GitLab
}

func (f *fixture) gitlabIntegrations(t *testing.T) []*core.Record {
	t.Helper()
	list, err := f.app.FindAllRecords(integrations.Collection, dbx.HashExp{"teamId": f.team.Id, "service": Service, "deletedAt": ""})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestCallbackInstallsGitLabCom(t *testing.T) {
	f := setup(t)
	state := map[string]any{"teamId": f.team.Id, "nonce": "nonce"}
	f.gl.set("POST gitlab.com/oauth/token", 200, `{"access_token":"user-token","token_type":"Bearer","expires_in":7200,"refresh_token":"user-refresh","scope":"read_api read_user","created_at":0}`)
	f.gl.set("GET gitlab.com/api/v4/user", 200, `{"id":42,"username":"ana","avatar_url":"https://a.test/ana.png"}`)

	res := f.callback(t, f.admin, callbackQuery(state), "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath {
		t.Fatalf("redirected to %s", loc)
	}
	_, body := f.gl.last("POST gitlab.com/oauth/token")
	var tokenReq map[string]string
	_ = json.Unmarshal([]byte(body), &tokenReq)
	if tokenReq["code"] != "123" || tokenReq["client_id"] != "env-id" || tokenReq["client_secret"] != "env-secret" || tokenReq["grant_type"] != "authorization_code" {
		t.Errorf("token request %v", tokenReq)
	}
	list := f.gitlabIntegrations(t)
	if len(list) != 1 {
		t.Fatalf("integrations = %d", len(list))
	}
	s := f.installed(t, list[0].Id)
	if s.URL != "" || s.Installation == nil || s.Installation.ID != 42 || s.Installation.Account != (account{ID: 42, Name: "ana", AvatarURL: "https://a.test/ana.png"}) {
		t.Errorf("settings %+v", s)
	}
	authn, err := f.app.FindRecordById(integrations.AuthenticationsCollection, list[0].GetString("authenticationId"))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := integrations.LoadAuthentication(authn, secretKey)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Token != "user-token" || stored.RefreshToken != "user-refresh" || authn.GetDateTime("expiresAt").IsZero() || authn.GetString("token") == "user-token" {
		t.Errorf("authentication %+v", stored)
	}
	var scopes []string
	_ = authn.UnmarshalJSONField("scopes", &scopes)
	if strings.Join(scopes, ",") != "read_api,read_user" {
		t.Errorf("scopes %v", scopes)
	}
	if !f.events.Has("integrations.create") {
		t.Error("no integrations.create event")
	}

	// The same GitLab account cannot be connected twice.
	res = f.callback(t, f.admin, callbackQuery(state), "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath+"?error=duplicate_account" {
		t.Errorf("duplicate redirected to %s", loc)
	}

	// A failure with GitLab lands on the settings page, as does an answer
	// without a token.
	for _, answer := range []fakeResponse{{status: 401, body: `{}`}, {status: 200, body: `{"token_type":"Bearer"}`}} {
		f.gl.set("POST gitlab.com/oauth/token", answer.status, answer.body)
		res = f.callback(t, f.admin, callbackQuery(state), "nonce").Expect(t, http.StatusFound)
		if loc := res.Header().Get("Location"); loc != settingsPath+"?error=unauthenticated" {
			t.Errorf("%d %s redirected to %s", answer.status, answer.body, loc)
		}
	}
	if _, err := f.p.gl.requestToken(context.Background(), "", map[string]string{}); err == nil {
		t.Error("a token response without a token was accepted")
	}
}

// connect calls gitlab.connect as the user.
func (f *fixture) connect(t *testing.T, user *core.Record, body string) testutil.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/gitlab.connect", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testutil.Session(t, f.app, user))
	return f.serve(t, req)
}

func TestConnect(t *testing.T) {
	f := setup(t)

	for _, tc := range []struct{ body, msg string }{
		{`{"url":"http://git.example.com","clientId":"a","clientSecret":"b"}`, `body.url: Invalid string: must start with "https://"`},
		{`{"url":"not a url","clientId":"a","clientSecret":"b"}`, "body.url: Invalid URL"},
		{`{"url":"https://git.example.com","clientId":"a"}`, "body: Either all of url, clientId, and clientSecret must be provided, or none of them."},
		{`{"clientId":1}`, "body.clientId: Invalid input: expected string"},
	} {
		res := f.connect(t, f.admin, tc.body).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != tc.msg {
			t.Errorf("%s: %v", tc.body, res.JSON["message"])
		}
	}
	member := testutil.User(t, f.app, f.team, "member@acme.test", "member")
	f.connect(t, member, `{}`).Expect(t, http.StatusForbidden)

	// A private instance is refused.
	res := f.connect(t, f.admin, `{"url":"https://127.0.0.1","clientId":"a","clientSecret":"b"}`).Expect(t, http.StatusBadRequest)
	if msg, _ := res.JSON["message"].(string); !strings.HasPrefix(msg, "DNS lookup 127.0.0.1 is not allowed.") {
		t.Errorf("private instance: %v", res.JSON)
	}

	// gitlab.com: the app's own OAuth app, and a nonce in the state.
	res = f.connect(t, f.admin, `{}`).Expect(t, http.StatusOK)
	redirect, _ := url.Parse(res.JSON["data"].(map[string]any)["redirectUrl"].(string))
	q := redirect.Query()
	var state oauthState
	_ = json.Unmarshal([]byte(q.Get("state")), &state)
	if redirect.Host != "gitlab.com" || redirect.Path != "/oauth/authorize" || q.Get("client_id") != "env-id" || q.Get("scope") != "read_api read_user" ||
		q.Get("redirect_uri") != baseURL+"/api/gitlab.callback" || state.TeamID != f.team.Id || state.Nonce == "" {
		t.Errorf("redirect %s", redirect)
	}
	if !strings.Contains(res.Header().Get("Set-Cookie"), nonceCookie+"="+state.Nonce) {
		t.Errorf("cookie %q", res.Header().Get("Set-Cookie"))
	}

	// A self-hosted instance: a pending authentication with its OAuth app,
	// linked to an integration with its URL.
	const instance = "https://93.184.215.14"
	res = f.connect(t, f.admin, `{"url":"`+instance+`/","clientId":"self-id","clientSecret":"self-secret"}`).Expect(t, http.StatusOK)
	redirect, _ = url.Parse(res.JSON["data"].(map[string]any)["redirectUrl"].(string))
	if redirect.Host != "93.184.215.14" || redirect.Query().Get("client_id") != "self-id" {
		t.Errorf("self-hosted redirect %s", redirect)
	}
	list := f.gitlabIntegrations(t)
	if len(list) != 1 || f.installed(t, list[0].Id).URL != instance {
		t.Fatalf("integrations %v", list)
	}
	pending, _ := pendingAuthentication(f.app, f.admin.Id, f.team.Id)
	if pending == nil || pending.Id != list[0].GetString("authenticationId") || pending.GetString("clientId") != "self-id" {
		t.Fatalf("pending %v", pending)
	}

	// The callback completes it with the instance's OAuth app, and
	// publishes integrations.create, which caches its projects. A gitlab.com
	// account with the same id is another account.
	f.integration(t, "", time.Now().Add(time.Hour), map[string]any{
		"settings": map[string]any{"gitlab": map[string]any{"installation": map[string]any{"id": 7, "account": map[string]any{"id": 7, "name": "other", "avatarUrl": ""}}}},
	})
	if f.events.Has("integrations.create") {
		t.Fatal("integrations.create before the callback")
	}
	f.gl.set("POST 93.184.215.14/oauth/token", 200, `{"access_token":"self-token","token_type":"Bearer","expires_in":0,"refresh_token":"r","scope":"read_api","created_at":0}`)
	f.gl.set("GET 93.184.215.14/api/v4/user", 200, `{"id":7,"username":"bo"}`)
	cb := f.callback(t, f.admin, callbackQuery(map[string]any{"teamId": f.team.Id, "nonce": "nonce"}), "nonce").Expect(t, http.StatusFound)
	if loc := cb.Header().Get("Location"); loc != settingsPath {
		t.Fatalf("callback redirected to %s", loc)
	}
	_, body := f.gl.last("POST 93.184.215.14/oauth/token")
	if !strings.Contains(body, `"client_secret":"self-secret"`) {
		t.Errorf("token request %s", body)
	}
	if s := f.installed(t, list[0].Id); s.URL != instance || s.Installation == nil || s.Installation.Account.Name != "bo" {
		t.Errorf("settings %+v", s)
	}
	if n := len(f.gitlabIntegrations(t)); n != 2 {
		t.Errorf("integrations = %d", n)
	}
	if !f.events.Has("integrations.create") {
		t.Error("no integrations.create event")
	}
	if p, _ := pendingAuthentication(f.app, f.admin.Id, f.team.Id); p != nil {
		t.Error("the authentication is still pending")
	}

	// Connecting the instance again resets the same authentication.
	f.connect(t, f.admin, `{"url":"`+instance+`","clientId":"new-id","clientSecret":"new-secret"}`).Expect(t, http.StatusOK)
	again, _ := pendingAuthentication(f.app, f.admin.Id, f.team.Id)
	if again == nil || again.Id != pending.Id || again.GetString("clientId") != "new-id" || again.GetString("refreshToken") != "" {
		t.Errorf("reconnected %v", again)
	}

	// Another admin may connect it again, and the callback finds the
	// authentication as theirs.
	admin2 := testutil.User(t, f.app, f.team, "admin2@acme.test", "admin")
	f.connect(t, admin2, `{"url":"`+instance+`","clientId":"id-2","clientSecret":"secret-2"}`).Expect(t, http.StatusOK)
	if p, _ := pendingAuthentication(f.app, admin2.Id, f.team.Id); p == nil || p.Id != pending.Id || p.GetString("clientId") != "id-2" {
		t.Errorf("reconnected by another admin %v", p)
	}

	// A gitlab.com flow drops the pending authentication of an abandoned
	// one, which its callback would otherwise take.
	f.connect(t, admin2, `{}`).Expect(t, http.StatusOK)
	if p, _ := pendingAuthentication(f.app, admin2.Id, f.team.Id); p != nil {
		t.Errorf("still pending %v", p)
	}
}

func TestWebhooks(t *testing.T) {
	f := setup(t)
	post := func(token, instance, body string) testutil.Response {
		req := httptest.NewRequest(http.MethodPost, "/api/gitlab.webhooks", strings.NewReader(body))
		if token != "" {
			req.Header.Set("X-Gitlab-Token", token)
		}
		if instance != "" {
			req.Header.Set("X-Gitlab-Instance", instance)
		}
		return f.serve(t, req)
	}
	jobsFor := func(teamID string) int {
		return count(t, f.app, "_jobs", dbx.And(dbx.HashExp{"name": "GitLabWebhookTask"}, dbx.NewExp("json_extract(payload, '$.teamId') = {:team}", dbx.Params{"team": teamID})))
	}
	body := `{"event_name":"project_destroy","project_id":1}`

	post("", "", body).Expect(t, http.StatusUnauthorized)
	post("wrong", "", body).Expect(t, http.StatusUnauthorized)
	post("env-secret", "https://gitlab.com/", body).Expect(t, http.StatusAccepted)
	if n := jobsFor(""); n != 1 {
		t.Errorf("gitlab.com jobs = %d", n)
	}

	// A self-hosted instance's hook is signed with a team's client secret,
	// and applies to that team only.
	f.integration(t, selfHost, time.Now().Add(time.Hour), nil)
	post("env-secret", selfHost, body).Expect(t, http.StatusUnauthorized)
	post("client-secret", selfHost+"/", body).Expect(t, http.StatusAccepted)
	if n := jobsFor(f.team.Id); n != 1 {
		t.Errorf("team jobs = %d", n)
	}
	if n := count(t, f.app, "_jobs", dbx.NewExp("json_extract(payload, '$.instance') = {:instance}", dbx.Params{"instance": selfHost})); n != 1 {
		t.Errorf("jobs of the instance = %d", n)
	}
	post("client-secret", selfHost, "not json").Expect(t, http.StatusBadRequest)
}

func TestWebhookTask(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	source := func(id, name, ownerID, owner string) string {
		return `{"id":"` + id + `","name":"` + name + `","owner":{"id":"` + ownerID + `","name":"` + owner + `"},"service":"gitlab"}`
	}
	i, _ := f.integration(t, "", time.Now().Add(time.Hour), map[string]any{
		"issueSources": json.RawMessage("[" + source("1", "api", "10", "acme") + "," + source("2", "web", "11", "acme/front") + "]"),
		"settings":     map[string]any{"gitlab": map[string]any{"installation": map[string]any{"id": 42, "account": map[string]any{"id": 42, "name": "ana", "avatarUrl": ""}}}},
	})
	other := testutil.Team(t, f.app, "Other")
	run := func(teamID, payload string) {
		t.Helper()
		if err := f.p.handleWebhook(ctx, f.app, webhookProps{Payload: json.RawMessage(payload), TeamID: teamID}); err != nil {
			t.Fatal(err)
		}
	}
	sources := func() []integrations.IssueSource {
		t.Helper()
		rec, _ := f.app.FindRecordById(integrations.Collection, i.Id)
		var out []integrations.IssueSource
		_ = rec.UnmarshalJSONField("issueSources", &out)
		return out
	}

	// A project renamed and moved.
	run(f.team.Id, `{"event_name":"project_rename","project_id":1,"name":"API","path_with_namespace":"acme/core/API","project_namespace_id":12}`)
	if s := sources()[0]; s.Name != "API" || s.Owner != (integrations.Owner{ID: "12", Name: "acme/core"}) {
		t.Errorf("renamed %+v", s)
	}

	// Another team's hook leaves the integration alone, as does another
	// instance's, whose ids name other projects.
	run(other.Id, `{"event_name":"project_destroy","project_id":1}`)
	if n := len(sources()); n != 2 {
		t.Errorf("other team changed sources: %d", n)
	}
	err := f.p.handleWebhook(ctx, f.app, webhookProps{Payload: json.RawMessage(`{"event_name":"project_destroy","project_id":1}`), TeamID: f.team.Id, Instance: selfHost})
	if n := len(sources()); err != nil || n != 2 {
		t.Errorf("another instance changed sources: %d %v", n, err)
	}

	// A renamed group, then a deleted one.
	run("", `{"event_name":"group_rename","old_full_path":"acme/front","full_path":"acme/web","group_id":20}`)
	if s := sources()[1]; s.Owner != (integrations.Owner{ID: "20", Name: "acme/web"}) {
		t.Errorf("group renamed %+v", s)
	}
	run("", `{"event_name":"group_destroy","full_path":"acme/web"}`)
	if s := sources(); len(s) != 1 || s[0].ID != "1" {
		t.Errorf("group destroyed %+v", s)
	}

	// A repository created by the account, then deleted. A branch created
	// later starts from no commit too, and does not add it again.
	created := `{"event_name":"repository_update","user_id":42,"project_id":3,"project":{"name":"new","path_with_namespace":"ana/new"},"changes":[{"before":"0000000000000000000000000000000000000000"}]}`
	run(f.team.Id, created)
	run(f.team.Id, created)
	if s := sources(); len(s) != 2 || s[1] != (integrations.IssueSource{ID: "3", Name: "new", Owner: integrations.Owner{Name: "ana"}, Service: Service}) {
		t.Errorf("created %+v", s)
	}
	run(f.team.Id, `{"event_name":"repository_update","user_id":42,"project_id":4,"project":{"name":"push","path_with_namespace":"ana/push"},"changes":[{"before":"1111111111111111111111111111111111111111"}]}`)
	run(f.team.Id, `{"event_name":"project_destroy","project_id":3}`)
	if s := sources(); len(s) != 1 {
		t.Errorf("destroyed %+v", s)
	}

	// Events without a name, or that the task ignores, do nothing, even
	// when their fields have other types, as the changes of a merge request.
	run("", `{}`)
	run("", `{"event_name":"push"}`)
	run("", `{"object_kind":"merge_request","event_type":"merge_request","changes":{"title":{"previous":"a","current":"b"}}}`)

	// A deleted user's integrations are deleted.
	run("", `{"event_name":"user_destroy","user_id":42}`)
	if n := len(f.gitlabIntegrations(t)); n != 0 {
		t.Errorf("integrations after user_destroy = %d", n)
	}
}
