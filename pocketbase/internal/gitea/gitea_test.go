package gitea

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const (
	baseURL   = "https://app.outline.test"
	secretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// giteaURL is a public address, which fetch.CheckURL lets through
	// without a DNS lookup.
	giteaURL  = "https://93.184.215.14"
	giteaHost = "93.184.215.14"
)

// Mirrors plugins/gitea/shared/GiteaUtils.test.ts.
func TestParseURL(t *testing.T) {
	const base = "https://gitea.example.com"
	issue, pr, proj := present.UnfurlTypeIssue, present.UnfurlTypePR, present.UnfurlTypeProject
	for _, tc := range []struct {
		url, instance string
		want          *resource
	}{
		{base + "/owner/repo/issues/12", base, &resource{Type: issue, Owner: "owner", Repo: "repo", ID: 12}},
		{base + "/owner/repo/pulls/3/files", base, &resource{Type: pr, Owner: "owner", Repo: "repo", ID: 3}},
		{base + "/owner/repo/", base, &resource{Type: proj, Owner: "owner", Repo: "repo"}},
		{"https://example.com/gitea/owner/repo/issues/1", "https://example.com/gitea/", &resource{Type: issue, Owner: "owner", Repo: "repo", ID: 1}},
		{"https://example.com/owner/repo/issues/1", "https://example.com/gitea/", nil},
		{"https://github.com/owner/repo/issues/1", base, nil},
		{base + "/owner/repo/src/branch/main", base, nil},
		{base + "/owner/repo/issues/new", base, nil},
		{base + "/explore/repos", base, nil},
		{base + "/owner", base, nil},
		{"not a url", base, nil},

		// Hosts compare as Node's URL.host, and dot segments resolve.
		{"https://GITEA.example.com:443/owner/repo/issues/12", "https://Gitea.Example.com", &resource{Type: issue, Owner: "owner", Repo: "repo", ID: 12}},
		{base + ":8443/owner/repo", base, nil},
		{base + "/owner/repo/issues/../pulls/3", base, &resource{Type: pr, Owner: "owner", Repo: "repo", ID: 3}},
		{base + "/../user", base, nil},
		{"https://example.com/gitea/../owner/repo", "https://example.com/gitea", nil},
	} {
		if got := parseURL(tc.url, tc.instance); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseURL(%q, %q) = %+v, want %+v", tc.url, tc.instance, got, tc.want)
		}
	}
}

// The instance is stored as Node's URL gives its origin and path.
func TestReadConnect(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Gitea.Example.com:443/":     "https://gitea.example.com",
		"https://example.com/gitea/./?x=1":   "https://example.com/gitea",
		"https://example.com/a/../gitea/":    "https://example.com/gitea",
		"https://example.com:8443/gitea#top": "https://example.com:8443/gitea",
	} {
		body, _ := json.Marshal(map[string]string{"url": raw, "clientId": "id", "clientSecret": "secret"})
		var b api.Body
		_ = json.Unmarshal(body, &b)
		if got, _, _, err := readConnect(b); err != nil || got != want {
			t.Errorf("readConnect(%q) = %q, %v, want %q", raw, got, err, want)
		}
	}
}

func TestColorForRepository(t *testing.T) {
	if got := colorForRepository(-1); got != repositoryColors[len(repositoryColors)-1] {
		t.Errorf("colorForRepository(-1) = %q", got)
	}
}

func TestNormalizeColor(t *testing.T) {
	for in, want := range map[string]string{"e11d21": "#e11d21", "#e11d21": "#e11d21", "": defaultLabelColor} {
		if got := normalizeColor(in); got != want {
			t.Errorf("normalizeColor(%q) = %q", in, got)
		}
	}
}

type fixture struct {
	app     core.App
	handler http.Handler
	gitea   *testutil.FakeHTTP
	p       *Plugin
	events  *testutil.Events
	team    *core.Record
	admin   *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	return setupWith(t, func(fake *testutil.FakeHTTP) http.RoundTripper { return fake })
}

// setupWith is setup with the plugin calling Gitea through the transport
// that transport returns, around the fake.
func setupWith(t *testing.T, transport func(fake *testutil.FakeHTTP) http.RoundTripper) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, gitea: &testutil.FakeHTTP{}, events: &testutil.Events{}}
	deps := service.Deps{
		Auth:      auth.Config{URL: baseURL, SecretKey: secretKey},
		SecretKey: secretKey,
		Content:   &content.Stub{},
		Events:    f.events,
	}.WithDefaults(app)
	events.Register(app, deps.Events, integrations.Audited...)
	f.p = Register(app, deps, Config{Client: &http.Client{Transport: transport(f.gitea)}})
	links.Register(app, deps, files.Config{SecretKey: "secret"}, f.p.UnfurlProvider())
	f.handler = testutil.Handler(t, app)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	return f
}

// integration is buildGiteaIntegration: a Gitea integration of the admin
// on the instance, connected unless pending, with a token that expires at
// expires.
func (f *fixture) integration(t *testing.T, team *core.Record, instance string, connected bool, expires time.Time) *core.Record {
	t.Helper()
	data := map[string]any{"service": Service, "userId": f.admin.Id, "teamId": team.Id, "clientId": "id", "clientSecret": "secret"}
	s := settings{URL: instance}
	if connected {
		data["token"], data["refreshToken"] = "token", "refresh"
		data["expiresAt"], _ = types.ParseDateTime(expires)
		s.Installation = &installation{ID: 42, Account: account{ID: 42, Name: "octo"}}
	}
	authn, err := integrations.SaveAuthentication(f.app, secretKey, data)
	if err != nil {
		t.Fatal(err)
	}
	return testutil.Save(t, f.app, integrations.Collection, map[string]any{
		"service": Service, "type": policy.IntegrationTypeEmbed, "teamId": team.Id, "userId": f.admin.Id,
		"authenticationId": authn.Id, "settings": map[string]any{"gitea": s},
	})
}

func (f *fixture) authentication(t *testing.T, id string) (*core.Record, *integrations.Authentication) {
	t.Helper()
	rec, err := f.app.FindRecordById(integrations.AuthenticationsCollection, id)
	if err != nil {
		return nil, nil
	}
	a, err := integrations.LoadAuthentication(rec, secretKey)
	if err != nil {
		t.Fatal(err)
	}
	return rec, a
}

const author = `{"id":7,"login":"octo","avatar_url":"https://a.test/a.png"}`

// Mirrors plugins/gitea/server/gitea.test.ts.
func TestUnfurl(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	actor := policy.NewActor(f.admin, f.team)
	unfurl := func(url string) (links.Unfurl, error) { return f.p.unfurl(ctx, f.app, url, actor) }
	inAnHour := time.Now().Add(time.Hour)

	// should not unfurl urls for another team's instance
	other := testutil.Team(t, f.app, "Other")
	f.integration(t, other, "https://gitea.example.com", true, inAnHour)
	if u, err := unfurl("https://gitea.example.com/owner/repo/issues/1"); u != nil || err != nil || f.gitea.Sent("GET gitea.example.com/api/v1/repos/owner/repo/issues/1") != 0 {
		t.Fatalf("other team's instance: %v %v", u, err)
	}

	// should not unfurl urls with a connection that is not authorized
	f.integration(t, f.team, "https://gitea.example.com", false, time.Time{})
	if u, err := unfurl("https://gitea.example.com/owner/repo/issues/1"); u != nil || err != nil {
		t.Fatalf("pending connection: %v %v", u, err)
	}

	// should unfurl an issue from an instance served from a sub-path
	f.integration(t, f.team, "https://example.com/gitea", true, inAnHour)
	f.gitea.Set("GET example.com/gitea/api/v1/repos/owner/repo/issues/12", 200, `{"number":12,"title":"Fix it","body":"Details","html_url":"https://example.com/gitea/owner/repo/issues/12","state":"open","user":`+author+`,"labels":[{"name":"bug","color":"e11d21"}],"created_at":"2026-01-01T00:00:00Z"}`)
	u, err := unfurl("https://example.com/gitea/owner/repo/issues/12")
	if err != nil || u["type"] != "issue" || u["id"] != "#12" || u["title"] != "Fix it" || u["description"] != "Details" {
		t.Fatalf("issue %v %v", u, err)
	}
	if labels := u["labels"].([]map[string]any); labels[0]["color"] != "#e11d21" {
		t.Errorf("labels %v", labels)
	}
	if state := u["state"].(map[string]any); state["name"] != "open" || state["color"] != "#21ba45" {
		t.Errorf("state %v", state)
	}
	req, _ := f.gitea.Last("GET example.com/gitea/api/v1/repos/owner/repo/issues/12")
	if req.Header.Get("Authorization") != "Bearer token" {
		t.Errorf("authorization %q", req.Header.Get("Authorization"))
	}

	// should unfurl a merged pull request
	connected := f.integration(t, f.team, "https://gitea.example.com", true, inAnHour)
	f.gitea.Set("GET gitea.example.com/api/v1/repos/owner/repo/pulls/3", 200, `{"number":3,"title":"Add feature","body":null,"html_url":"h","state":"closed","merged":true,"draft":false,"user":`+author+`,"created_at":"c"}`)
	u, err = unfurl("https://gitea.example.com/owner/repo/pulls/3")
	if err != nil || u["type"] != "pull" || u["id"] != "#3" || u["description"] != "" {
		t.Fatalf("pull request %v %v", u, err)
	}
	if state := u["state"].(map[string]any); state["name"] != "merged" || state["draft"] != false || state["color"] != "#a333c8" {
		t.Errorf("merged state %v", state)
	}

	// should unfurl a repository with issue progress
	f.gitea.Set("GET gitea.example.com/api/v1/repos/owner/repo", 200, `{"id":5,"name":"repo","full_name":"owner/repo","description":"A repository","html_url":"h","private":true,"owner":`+author+`,"topics":["docs"],"open_issues_count":1,"created_at":"c"}`)
	f.gitea.SetRoute("GET gitea.example.com/api/v1/repos/owner/repo/issues", testutil.FakeRoute{Status: 200, Body: `[{}]`, Header: http.Header{"X-Total-Count": {"3"}}})
	u, err = unfurl("https://gitea.example.com/owner/repo")
	if err != nil || u["type"] != "project" || u["name"] != "repo" || u["progress"] != 0.75 || u["labels"].([]map[string]any)[0]["name"] != "docs" {
		t.Fatalf("repository %v %v", u, err)
	}
	if state := u["state"].(map[string]any); state["type"] != "private" || state["name"] != "Private" {
		t.Errorf("repository state %v", state)
	}
	if lead := u["lead"].(map[string]any); lead["name"] != "octo" {
		t.Errorf("lead %v", lead)
	}
	req, _ = f.gitea.Last("GET gitea.example.com/api/v1/repos/owner/repo/issues")
	if q := req.URL.Query(); q.Get("state") != "closed" || q.Get("type") != "issues" || q.Get("limit") != "1" {
		t.Errorf("closed issues request %s", req.URL)
	}

	// Without the issue list, the repository has no closed issues.
	f.gitea.Set("GET gitea.example.com/api/v1/repos/owner/repo/issues", 404, `{}`)
	if u, _ = unfurl("https://gitea.example.com/owner/repo"); u["progress"] != 0.0 {
		t.Errorf("progress without issues %v", u["progress"])
	}

	// should return an error when the request fails
	_, err = unfurl("https://gitea.example.com/owner/repo/issues/1")
	if ue, ok := err.(*links.UnfurlError); !ok || ue.Message != "Error while requesting /repos/owner/repo/issues/1 from Gitea; status: 404" {
		t.Errorf("failed request: %v", err)
	}

	// should refresh an expired token with the stored credentials
	rec, _ := f.authentication(t, connected.GetString("authenticationId"))
	expired, _ := types.ParseDateTime(time.Now().Add(-time.Second))
	rec.Set("expiresAt", expired)
	if err := f.app.Save(rec); err != nil {
		t.Fatal(err)
	}
	f.gitea.Set("POST gitea.example.com/login/oauth/access_token", 200, `{"access_token":"new-token","refresh_token":"new-refresh","token_type":"bearer","expires_in":3600}`)
	_, _ = unfurl("https://gitea.example.com/owner/repo/issues/1")
	_, body := f.gitea.Last("POST gitea.example.com/login/oauth/access_token")
	var tokenReq map[string]string
	_ = json.Unmarshal([]byte(body), &tokenReq)
	if !reflect.DeepEqual(tokenReq, map[string]string{"refresh_token": "refresh", "client_id": "id", "client_secret": "secret", "grant_type": "refresh_token"}) {
		t.Errorf("refresh request %v", tokenReq)
	}
	req, _ = f.gitea.Last("GET gitea.example.com/api/v1/repos/owner/repo/issues/1")
	if req.Header.Get("Authorization") != "Bearer new-token" {
		t.Errorf("authorization after refresh %q", req.Header.Get("Authorization"))
	}
	if _, a := f.authentication(t, connected.GetString("authenticationId")); a.Token != "new-token" || a.RefreshToken != "new-refresh" {
		t.Errorf("stored %+v", a)
	}
}

// Mirrors gitea.test.ts (GiteaIssueProvider.fetchSources).
func TestFetchSources(t *testing.T) {
	f := setup(t)
	i := f.integration(t, f.team, "https://gitea.example.com", true, time.Now().Add(-time.Second))
	f.gitea.Set("POST gitea.example.com/login/oauth/access_token", 200, `{"access_token":"new-token","refresh_token":"new-refresh","token_type":"bearer","expires_in":3600}`)
	f.gitea.Set("GET gitea.example.com/api/v1/user/repos", 200, `[{"id":1,"name":"repo","full_name":"octo/repo","html_url":"h","owner":`+author+`,"created_at":"c"}]`)
	sources, err := f.p.Integrations().FetchSources(context.Background(), f.app, i)
	want := []integrations.IssueSource{{ID: "1", Name: "repo", Owner: integrations.Owner{ID: "7", Name: "octo"}, Service: Service}}
	if err != nil || !reflect.DeepEqual(sources, want) {
		t.Fatalf("sources %+v %v", sources, err)
	}
	req, _ := f.gitea.Last("GET gitea.example.com/api/v1/user/repos")
	if req.Header.Get("Authorization") != "Bearer new-token" || req.URL.Query().Get("limit") != "50" {
		t.Errorf("request %s %v", req.URL, req.Header)
	}

	// A failure leaves no sources.
	f.gitea.Set("GET gitea.example.com/api/v1/user/repos", 500, `{}`)
	if sources, err := f.p.Integrations().FetchSources(context.Background(), f.app, i); err != nil || len(sources) != 0 {
		t.Errorf("failed sources %+v %v", sources, err)
	}
}

func (f *fixture) serve(t *testing.T, req *http.Request) testutil.Response {
	t.Helper()
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	res := testutil.Response{ResponseRecorder: rec}
	_ = json.Unmarshal(rec.Body.Bytes(), &res.JSON)
	return res
}

// connect calls gitea.connect as the user, and returns the response and
// the state of the redirect URL.
func (f *fixture) connect(t *testing.T, user *core.Record, body string) (testutil.Response, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/gitea.connect", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testutil.Session(t, f.app, user))
	res := f.serve(t, req)
	data, _ := res.JSON["data"].(map[string]any)
	redirect, _ := data["redirectUrl"].(string)
	u, _ := url.Parse(redirect)
	return res, u.Query().Get("state")
}

// callback calls gitea.callback as the user, with the nonce of the state
// in its cookie.
func (f *fixture) callback(t *testing.T, user *core.Record, state string) testutil.Response {
	t.Helper()
	var s oauthState
	_ = json.Unmarshal([]byte(state), &s)
	req := httptest.NewRequest(http.MethodGet, "/api/gitea.callback?"+url.Values{"state": {state}, "code": {"123"}}.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+testutil.Session(t, f.app, user))
	if s.Nonce != "" {
		req.AddCookie(&http.Cookie{Name: nonceCookie, Value: s.Nonce})
	}
	return f.serve(t, req)
}

func (f *fixture) giteaIntegrations(t *testing.T) []*core.Record {
	t.Helper()
	list, err := f.app.FindAllRecords(integrations.Collection, dbx.HashExp{"teamId": f.team.Id, "service": Service})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func connectBody(clientID string) string {
	return `{"url":"` + giteaURL + `","clientId":"` + clientID + `","clientSecret":"secret"}`
}

// Mirrors plugins/gitea/server/api/gitea.test.ts (#gitea.connect).
func TestConnect(t *testing.T) {
	f := setup(t)

	// should require all of url, clientId and clientSecret, and an https url
	for _, tc := range []struct{ body, msg string }{
		{`{"url":"` + giteaURL + `"}`, "body.clientId: Invalid input: expected string, received undefined"},
		{`{"url":"http://93.184.215.14","clientId":"id","clientSecret":"s"}`, `body.url: Invalid string: must start with "https://"`},
		{`{"url":"` + giteaURL + `","clientId":" ","clientSecret":"s"}`, "body.clientId: Too small: expected string to have >=1 characters"},
		{`{"clientId":"id","clientSecret":"s"}`, "body.url: Invalid input: expected string, received undefined"},
	} {
		res, _ := f.connect(t, f.admin, tc.body)
		res.Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != tc.msg {
			t.Errorf("%s: %v", tc.body, res.JSON["message"])
		}
	}

	// should not allow a member to connect
	member := testutil.User(t, f.app, f.team, "member@acme.test", "member")
	res, _ := f.connect(t, member, connectBody("id"))
	res.Expect(t, http.StatusForbidden)

	// A private instance is refused.
	res, _ = f.connect(t, f.admin, `{"url":"https://10.0.0.1","clientId":"id","clientSecret":"s"}`)
	res.Expect(t, http.StatusBadRequest)

	// should create a pending integration and return the redirect url
	res, state := f.connect(t, f.admin, `{"url":"`+giteaURL+`/?x=1","clientId":" id ","clientSecret":"secret"}`)
	res.Expect(t, http.StatusOK)
	redirect, _ := url.Parse(res.JSON["data"].(map[string]any)["redirectUrl"].(string))
	if redirect.Scheme+"://"+redirect.Host != giteaURL || redirect.Path != "/login/oauth/authorize" || redirect.Query().Get("client_id") != "id" ||
		redirect.Query().Get("scope") != "read:user read:organization read:repository read:issue" || state == "" {
		t.Errorf("redirect %s", redirect)
	}
	list := f.giteaIntegrations(t)
	if len(list) != 1 || settingsOf(list[0]) != (settings{URL: giteaURL}) {
		t.Fatalf("integrations %v", list)
	}
	if rec, a := f.authentication(t, list[0].GetString("authenticationId")); a.ClientID != "id" || a.Token != "" || rec.GetString("clientSecret") == "secret" {
		t.Errorf("pending authentication %+v", a)
	}

	// should remove an earlier connection attempt by the same user
	f.connect(t, f.admin, connectBody("id2"))
	list = f.giteaIntegrations(t)
	if len(list) != 1 {
		t.Fatalf("integrations after reconnect = %d", len(list))
	}
	if _, a := f.authentication(t, list[0].GetString("authenticationId")); a.ClientID != "id2" {
		t.Errorf("authentication %+v", a)
	}
	var n int
	_ = f.app.DB().Select("count(*)").From(integrations.AuthenticationsCollection).Where(dbx.HashExp{"service": Service, "teamId": f.team.Id}).Row(&n)
	if n != 1 {
		t.Errorf("authentications = %d", n)
	}
}

// Mirrors gitea.test.ts (#gitea.callback and #gitea.connect reconnect).
func TestCallback(t *testing.T) {
	f := setup(t)
	member := testutil.User(t, f.app, f.team, "member@acme.test", "member")
	viewer := testutil.User(t, f.app, f.team, "viewer@acme.test", "viewer")

	// should reject callback when state nonce does not match cookie
	req := httptest.NewRequest(http.MethodGet, "/api/gitea.callback?"+url.Values{"state": {`{"teamId":"` + f.team.Id + `","nonce":"attacker-nonce"}`}, "code": {"123"}}.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+testutil.Session(t, f.app, f.admin))
	if res := f.serve(t, req).Expect(t, http.StatusBadRequest); res.JSON["error"] != "state_mismatch" {
		t.Errorf("nonce mismatch %v", res.JSON)
	}

	// should fail when state is not valid JSON
	f.callback(t, f.admin, "bad").Expect(t, http.StatusBadRequest)

	// should not allow a member or a viewer to create an integration
	state := `{"teamId":"` + f.team.Id + `","nonce":"nonce"}`
	for _, u := range []*core.Record{member, viewer} {
		f.callback(t, u, state).Expect(t, http.StatusForbidden)
	}

	// should redirect with an error when there is no pending connection
	res := f.callback(t, f.admin, state).Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath+"?error=unauthenticated" {
		t.Errorf("no pending connection: %s", loc)
	}

	// should complete the pending connection
	_, state = f.connect(t, f.admin, connectBody("id"))
	f.gitea.Set("POST "+giteaHost+"/login/oauth/access_token", 200, `{"access_token":"access","refresh_token":"refresh","token_type":"bearer","expires_in":3600}`)
	f.gitea.Set("GET "+giteaHost+"/api/v1/user", 200, `{"id":42,"login":"octo","avatar_url":"`+giteaURL+`/avatar.png"}`)
	res = f.callback(t, f.admin, state).Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath {
		t.Fatalf("redirected to %s", loc)
	}
	_, body := f.gitea.Last("POST " + giteaHost + "/login/oauth/access_token")
	var tokenReq map[string]string
	_ = json.Unmarshal([]byte(body), &tokenReq)
	if tokenReq["code"] != "123" || tokenReq["client_id"] != "id" || tokenReq["client_secret"] != "secret" || tokenReq["redirect_uri"] != baseURL+callbackPath {
		t.Errorf("token request %v", tokenReq)
	}
	list := f.giteaIntegrations(t)
	if len(list) != 1 {
		t.Fatalf("integrations = %d", len(list))
	}
	integration := list[0]
	want := settings{URL: giteaURL, Installation: &installation{ID: 42, Account: account{ID: 42, Name: "octo", AvatarURL: giteaURL + "/avatar.png"}}}
	if got := settingsOf(integration); !reflect.DeepEqual(got, want) {
		t.Errorf("settings %+v", got)
	}
	authn, a := f.authentication(t, integration.GetString("authenticationId"))
	if a.Token != "access" || a.RefreshToken != "refresh" || authn.GetDateTime("expiresAt").IsZero() {
		t.Errorf("authentication %+v", a)
	}
	if !f.events.Has("integrations.create") {
		t.Error("no integrations.create event")
	}

	// should keep the connected integration working until the callback
	// succeeds
	_, state = f.connect(t, f.admin, `{"url":"`+giteaURL+`","clientId":"id2","clientSecret":"secret2"}`)
	if _, a := f.authentication(t, integration.GetString("authenticationId")); a.Token != "access" || a.ClientID != "id" {
		t.Errorf("connected authentication changed %+v", a)
	}
	if n := len(f.giteaIntegrations(t)); n != 2 {
		t.Errorf("integrations while reconnecting = %d", n)
	}

	// should move the new authentication to the connected integration
	f.gitea.Set("POST "+giteaHost+"/login/oauth/access_token", 200, `{"access_token":"new-token","refresh_token":"new-refresh","token_type":"bearer","expires_in":3600}`)
	f.gitea.Set("GET "+giteaHost+"/api/v1/user", 200, `{"id":43,"login":"other","avatar_url":"a"}`)
	res = f.callback(t, f.admin, state).Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); strings.Contains(loc, "error=") {
		t.Fatalf("reconnect redirected to %s", loc)
	}
	list = f.giteaIntegrations(t)
	if len(list) != 1 || list[0].Id != integration.Id {
		t.Fatalf("integrations after reconnect %v", list)
	}
	if _, a := f.authentication(t, list[0].GetString("authenticationId")); a.Token != "new-token" || a.ClientID != "id2" {
		t.Errorf("moved authentication %+v", a)
	}
	if s := settingsOf(list[0]); s.Installation.ID != 43 {
		t.Errorf("settings %+v", s)
	}
	if rec, _ := f.authentication(t, integration.GetString("authenticationId")); rec != nil {
		t.Error("the previous authentication was kept")
	}
}

// blockFirstToken holds the first token request until release is closed.
type blockFirstToken struct {
	http.RoundTripper
	sent             atomic.Int32
	started, release chan struct{}
}

func (b *blockFirstToken) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/access_token") && b.sent.Add(1) == 1 {
		close(b.started)
		<-b.release
	}
	return b.RoundTripper.RoundTrip(req)
}

// A callback that completes the pending connection while another one of
// it waits on Gitea does not make the other drop it as a reconnection.
func TestConcurrentCallbacks(t *testing.T) {
	block := &blockFirstToken{started: make(chan struct{}), release: make(chan struct{})}
	f := setupWith(t, func(fake *testutil.FakeHTTP) http.RoundTripper {
		block.RoundTripper = fake
		return block
	})
	_, state := f.connect(t, f.admin, connectBody("id"))
	f.gitea.Set("POST "+giteaHost+"/login/oauth/access_token", 200, `{"access_token":"access","refresh_token":"refresh","token_type":"bearer","expires_in":3600}`)
	f.gitea.Set("GET "+giteaHost+"/api/v1/user", 200, `{"id":42,"login":"octo","avatar_url":"a"}`)

	var (
		wg     sync.WaitGroup
		second testutil.Response
	)
	wg.Go(func() { second = f.callback(t, f.admin, state) })
	<-block.started
	f.callback(t, f.admin, state).Expect(t, http.StatusFound)
	close(block.release)
	wg.Wait()
	second.Expect(t, http.StatusFound)

	list := f.giteaIntegrations(t)
	if len(list) != 1 {
		t.Fatalf("integrations = %d", len(list))
	}
	if rec, a := f.authentication(t, list[0].GetString("authenticationId")); rec == nil || a.Token != "access" {
		t.Errorf("authentication %v", a)
	}
}
