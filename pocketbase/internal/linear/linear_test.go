package linear

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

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
	apiHost   = "api.linear.test"
	linearAPI = "https://" + apiHost
)

func TestParseURL(t *testing.T) {
	for raw, want := range map[string]*resource{
		"https://linear.app/acme/issue/ENG-1/fix-it":   {WorkspaceKey: "acme", Type: present.UnfurlTypeIssue, ID: "ENG-1"},
		"https://linear.app/acme/project/roadmap-a1b2": {WorkspaceKey: "acme", Type: present.UnfurlTypeProject, ID: "roadmap-a1b2"},
		"https://Linear.APP/acme/issue/ENG-1":          {WorkspaceKey: "acme", Type: present.UnfurlTypeIssue, ID: "ENG-1"},
		"https://linear.app/acme/view/abc":             nil,
		"https://linear.app/acme/issue":                nil,
		"https://example.com/acme/issue/ENG-1":         nil,
		"not a url":                                    nil,
	} {
		if got := parseURL(raw); !reflect.DeepEqual(got, want) {
			t.Errorf("parseURL(%q) = %+v, want %+v", raw, got, want)
		}
	}
}

func TestRegisterNeedsCredentials(t *testing.T) {
	app := testutil.App(t)
	p := Register(app, service.Deps{}.WithDefaults(app), Config{ClientID: "id"})
	if p != nil || p.UnfurlProvider() != nil || p.Integrations() != nil {
		t.Error("the plugin is on without a client secret")
	}
}

type fixture struct {
	app     core.App
	handler http.Handler
	linear  *testutil.FakeHTTP
	jobs    *testutil.Jobs
	events  *testutil.Events
	p       *Plugin
	team    *core.Record
	admin   *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, linear: &testutil.FakeHTTP{}, jobs: &testutil.Jobs{}, events: &testutil.Events{}}
	deps := service.Deps{
		Auth:      auth.Config{URL: baseURL, SecretKey: secretKey},
		SecretKey: secretKey,
		Content:   &content.Stub{},
		Jobs:      f.jobs,
		Events:    f.events,
	}.WithDefaults(app)
	events.Register(app, deps.Events, integrations.Audited...)
	f.p = Register(app, deps, Config{ClientID: "client", ClientSecret: "secret", APIURL: linearAPI, Client: f.linear.Client()})
	links.Register(app, deps, files.Config{SecretKey: "secret"}, f.p.UnfurlProvider())
	f.handler = testutil.Handler(t, app)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	return f
}

// integration is a Linear integration of the workspace, with a token that
// expires at expires.
func (f *fixture) integration(t *testing.T, key, token string, expires time.Time) *core.Record {
	t.Helper()
	data := map[string]any{"service": Service, "userId": f.admin.Id, "teamId": f.team.Id, "token": token, "refreshToken": "refresh-" + token}
	data["expiresAt"], _ = types.ParseDateTime(expires)
	authn, err := integrations.SaveAuthentication(f.app, secretKey, data)
	if err != nil {
		t.Fatal(err)
	}
	return testutil.Save(t, f.app, integrations.Collection, map[string]any{
		"service": Service, "type": policy.IntegrationTypeEmbed, "teamId": f.team.Id, "userId": f.admin.Id,
		"authenticationId": authn.Id, "settings": map[string]any{"linear": settings{Workspace: workspace{ID: key, Name: key, Key: key}}},
	})
}

// graphql answers Linear's GraphQL endpoint by the query's operation, and
// records the token of each call.
func (f *fixture) graphql(answers map[string]string) *[]string {
	var tokens []string
	f.linear.Handle("POST "+apiHost+"/graphql", func(req *http.Request, body string) testutil.FakeRoute {
		tokens = append(tokens, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
		var q struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal([]byte(body), &q)
		for op, data := range answers {
			if strings.Contains(q.Query, op) {
				return testutil.FakeRoute{Status: 200, Body: data}
			}
		}
		return testutil.FakeRoute{Status: 400, Body: `{"errors":[{"message":"unexpected query"}]}`}
	})
	return &tokens
}

func (f *fixture) unfurl(t *testing.T, raw string, user *core.Record) (links.Unfurl, error) {
	t.Helper()
	return f.p.unfurl(context.Background(), f.app, raw, policy.NewActor(user, f.team))
}

const issueData = `{"data":{"issue":{
	"identifier":"ENG-1","title":"Fix it","description":null,"url":"https://linear.app/acme/issue/ENG-1/fix-it",
	"createdAt":"2026-01-02T03:04:05.000Z","creator":null,"botActor":null,
	"state":{"type":"started","name":"Review","color":"#f00"},
	"labels":{"nodes":[{"name":"bug","color":"#eb5757"}]},
	"team":{"states":{"nodes":[{"name":"Review","position":2},{"name":"In Progress","position":1},{"name":"QA","position":3}]}}}}}`

func TestUnfurl(t *testing.T) {
	f := setup(t)
	member := testutil.User(t, f.app, f.team, "member@acme.test", "member")

	// Not a Linear URL, or no integration: not this provider's.
	if u, err := f.unfurl(t, "https://example.com/acme/issue/ENG-1", member); u != nil || err != nil {
		t.Errorf("other URL %v %v", u, err)
	}
	if u, err := f.unfurl(t, "https://linear.app/acme/issue/ENG-1/fix-it", member); u != nil || err != nil {
		t.Errorf("no integration %v %v", u, err)
	}

	f.integration(t, "other", "other-token", time.Now().Add(time.Hour))
	f.integration(t, "acme", "acme-token", time.Now().Add(time.Hour))
	tokens := f.graphql(map[string]string{
		"query Issue": issueData,
		"query Project": `{"data":{"project":{"id":"p1","name":"Roadmap","color":null,"description":"Plans","url":"https://linear.app/acme/project/roadmap-a1b2",
			"progress":0.25,"createdAt":"2026-01-01T00:00:00.000Z","targetDate":"2026-06-30","lead":{"name":"Ada","avatarUrl":null},
			"status":{"type":"started","name":"In Progress","color":"#0f0"},"labels":{"nodes":[]}}}}`,
	})

	// The issue is read with the integration of its workspace. Without a
	// creator, its author is unknown; Review is the second of three
	// started states, with done after them.
	u, err := f.unfurl(t, "https://linear.app/acme/issue/ENG-1/fix-it", member)
	if err != nil {
		t.Fatal(err)
	}
	var description *string
	want := links.Unfurl{
		"type": present.UnfurlTypeIssue, "url": "https://linear.app/acme/issue/ENG-1/fix-it", "id": "ENG-1", "title": "Fix it",
		"description": description, "author": map[string]any{"name": "Unknown", "avatarUrl": ""},
		"labels":    []map[string]any{{"name": "bug", "color": "#eb5757"}},
		"state":     map[string]any{"type": "started", "name": "Review", "color": "#f00", "completionPercentage": 0.5},
		"createdAt": "2026-01-02T03:04:05.000Z",
	}
	if !reflect.DeepEqual(u, want) {
		t.Errorf("issue\n got %#v\nwant %#v", u, want)
	}
	if len(*tokens) != 1 || (*tokens)[0] != "acme-token" {
		t.Errorf("tokens %v", *tokens)
	}

	// A project's color falls back to its status's.
	u, err = f.unfurl(t, "https://linear.app/acme/project/roadmap-a1b2/overview", member)
	if err != nil {
		t.Fatal(err)
	}
	if u["color"] != "#0f0" || !reflect.DeepEqual(u["lead"], map[string]any{"name": "Ada", "avatarUrl": ""}) || u["progress"] != 0.25 || *u["targetDate"].(*string) != "2026-06-30" {
		t.Errorf("project %#v", u)
	}

	// Another workspace is read with the first integration.
	*tokens = nil
	if _, err := f.unfurl(t, "https://linear.app/elsewhere/issue/ENG-1/fix-it", member); err != nil {
		t.Fatal(err)
	}
	if (*tokens)[0] != "other-token" {
		t.Errorf("fallback token %v", *tokens)
	}

	// A missing resource is a cached failure.
	f.graphql(map[string]string{"query Issue": `{"data":{"issue":null}}`})
	_, err = f.unfurl(t, "https://linear.app/acme/issue/ENG-2/gone", member)
	if unfurlErr, ok := err.(*links.UnfurlError); !ok || unfurlErr.Message != "Resource not found" {
		t.Errorf("missing issue %v", err)
	}
	f.graphql(map[string]string{})
	_, err = f.unfurl(t, "https://linear.app/acme/issue/ENG-2/gone", member)
	if unfurlErr, ok := err.(*links.UnfurlError); !ok || unfurlErr.Message != "unexpected query" {
		t.Errorf("graphql error %v", err)
	}
}

func TestUnfurlRefreshesToken(t *testing.T) {
	f := setup(t)
	i := f.integration(t, "acme", "old", time.Now().Add(time.Minute))
	f.linear.Set("POST "+apiHost+"/oauth/token", 200, `{"access_token":"new","refresh_token":"refresh-new","token_type":"Bearer","expires_in":3600,"scope":"read"}`)
	tokens := f.graphql(map[string]string{"query Issue": issueData})
	if _, err := f.unfurl(t, "https://linear.app/acme/issue/ENG-1/fix-it", f.admin); err != nil {
		t.Fatal(err)
	}
	if (*tokens)[0] != "new" {
		t.Errorf("tokens %v", *tokens)
	}
	req, body := f.linear.Last("POST " + apiHost + "/oauth/token")
	form, _ := url.ParseQuery(body)
	if req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "refresh-old" || form.Get("client_secret") != "secret" {
		t.Errorf("refresh request %s", body)
	}
	authn, err := integrations.IntegrationAuthentication(f.app, secretKey, i)
	if err != nil || authn.Token != "new" {
		t.Errorf("stored token %+v %v", authn, err)
	}
}

func TestCompletionPercentage(t *testing.T) {
	states := func(names ...string) []workflowState {
		out := make([]workflowState, len(names))
		for i, n := range names {
			// Out of order, as the API may list them.
			out[len(names)-1-i] = workflowState{Name: n, Position: float64(i)}
		}
		return out
	}
	for _, tc := range []struct {
		states []string
		state  state
		want   float64
	}{
		{nil, state{Type: "unstarted", Name: "Todo"}, 0.5},
		{[]string{"Doing"}, state{Type: "started", Name: "Doing"}, 0.5},
		{[]string{"Doing", "Review"}, state{Type: "started", Name: "Doing"}, 0.5},
		{[]string{"Doing", "Review"}, state{Type: "started", Name: "Review"}, 0.75},
		{[]string{"A", "B", "C"}, state{Type: "started", Name: "C"}, 0.75},
		{[]string{"A", "B", "C"}, state{Type: "started", Name: "Z"}, 0.5},
	} {
		if got := completionPercentage(states(tc.states...), &tc.state); got != tc.want {
			t.Errorf("%v %+v = %v, want %v", tc.states, tc.state, got, tc.want)
		}
	}
}

// callback calls linear.callback as the user, with the nonce cookie.
func (f *fixture) callback(t *testing.T, user *core.Record, query url.Values, nonce string) testutil.Response {
	t.Helper()
	c := testutil.NewClient(t, f.app, f.handler, user)
	c.Header.Set("Cookie", nonceCookie+"="+nonce)
	return c.Get(callbackPath + "?" + query.Encode())
}

// Mirrors plugins/linear/server/api/linear.test.ts.
func TestCallback(t *testing.T) {
	f := setup(t)
	state := `{"teamId":"` + f.team.Id + `","nonce":"nonce"}`

	// should reject callback when state nonce does not match cookie
	res := f.callback(t, f.admin, url.Values{"state": {`{"teamId":"` + f.team.Id + `","nonce":"attacker-nonce"}`}, "code": {"123"}}, "nonce").Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "state_mismatch" {
		t.Errorf("nonce mismatch %v", res.JSON)
	}

	// should reject callback when nonce is missing from state
	f.callback(t, f.admin, url.Values{"state": {`{"teamId":"` + f.team.Id + `"}`}, "code": {"123"}}, "nonce").Expect(t, http.StatusBadRequest)

	// should fail when state is not valid JSON
	f.callback(t, f.admin, url.Values{"state": {"bad"}, "code": {"123"}}, "nonce").Expect(t, http.StatusBadRequest)

	// should not allow a member or a viewer to create an integration
	for _, role := range []string{"member", "viewer"} {
		u := testutil.User(t, f.app, f.team, role+"@acme.test", role)
		f.callback(t, u, url.Values{"state": {state}, "code": {"123"}}, "nonce").Expect(t, http.StatusForbidden)
	}

	// The schema: a code or an error, not both.
	f.callback(t, f.admin, url.Values{"state": {state}}, "nonce").Expect(t, http.StatusBadRequest)
	f.callback(t, f.admin, url.Values{"state": {state}, "code": {"1"}, "error": {"x"}}, "nonce").Expect(t, http.StatusBadRequest)

	// An error from Linear goes back to the settings page.
	res = f.callback(t, f.admin, url.Values{"state": {state}, "error": {"access_denied"}}, "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath+"?error=access_denied" {
		t.Errorf("error redirect %s", loc)
	}

	// A failed exchange lands on error=unknown.
	res = f.callback(t, f.admin, url.Values{"state": {state}, "code": {"123"}}, "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath+"?error=unknown" {
		t.Errorf("failed exchange %s", loc)
	}

	// An answer without an organization installs nothing.
	f.linear.Set("POST "+apiHost+"/oauth/token", 200, `{"access_token":"access","token_type":"Bearer","expires_in":3600,"scope":"read"}`)
	f.graphql(map[string]string{"organization": `{"data":{"organization":null}}`})
	res = f.callback(t, f.admin, url.Values{"state": {state}, "code": {"123"}}, "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath+"?error=unknown" {
		t.Errorf("no organization %s", loc)
	}
	if list, err := integrations.Find(f.app, Service, f.team.Id, nil); err != nil || len(list) != 0 {
		t.Errorf("integrations without an organization %d %v", len(list), err)
	}
}

func TestCallbackInstalls(t *testing.T) {
	f := setup(t)
	f.linear.Set("POST "+apiHost+"/oauth/token", 200, `{"access_token":"access","refresh_token":"refresh","token_type":"Bearer","expires_in":3600,"scope":"read issues:create"}`)
	f.graphql(map[string]string{"organization": `{"data":{"organization":{"id":"org-1","name":"Acme","urlKey":"acme","logoUrl":"https://cdn.linear.test/logo.png"}}}`})
	state := `{"teamId":"` + f.team.Id + `","nonce":"nonce"}`
	res := f.callback(t, f.admin, url.Values{"state": {state}, "code": {"123"}}, "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath {
		t.Fatalf("redirected to %s", loc)
	}

	_, body := f.linear.Last("POST " + apiHost + "/oauth/token")
	form, _ := url.ParseQuery(body)
	if form.Get("code") != "123" || form.Get("client_id") != "client" || form.Get("client_secret") != "secret" || form.Get("redirect_uri") != baseURL+callbackPath || form.Get("grant_type") != "authorization_code" {
		t.Errorf("token request %s", body)
	}

	list, err := integrations.Find(f.app, Service, f.team.Id, nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("integrations %d %v", len(list), err)
	}
	i := list[0]
	if s := settingsOf(i); s.Workspace != (workspace{ID: "org-1", Name: "Acme", Key: "acme", LogoURL: "https://cdn.linear.test/logo.png"}) || i.GetString("type") != policy.IntegrationTypeEmbed {
		t.Errorf("integration %v", i.Get("settings"))
	}
	if !f.events.Has("integrations.create") {
		t.Error("no integrations.create event")
	}
	authn, err := integrations.IntegrationAuthentication(f.app, secretKey, i)
	if err != nil || authn.Token != "access" || authn.RefreshToken != "refresh" || authn.Record.GetDateTime("expiresAt").IsZero() {
		t.Fatalf("authentication %+v %v", authn, err)
	}
	var scopes []string
	_ = authn.Record.UnmarshalJSONField("scopes", &scopes)
	if !reflect.DeepEqual(scopes, []string{"read", "issues:create"}) {
		t.Errorf("scopes %v", scopes)
	}
	want := integrations.LogoProps{IntegrationID: i.Id, LogoURL: "https://cdn.linear.test/logo.png", SettingsPath: []string{"linear", "workspace", "logoUrl"}, TokenDomain: "linear.app"}
	if jobs := f.jobs.Named(integrations.UploadLogoTask); len(jobs) != 1 || !reflect.DeepEqual(jobs[0], want) {
		t.Errorf("logo jobs %#v", jobs)
	}
}

func TestUninstall(t *testing.T) {
	f := setup(t)
	i := f.integration(t, "acme", "token", time.Now().Add(time.Hour))
	f.linear.Set("POST "+apiHost+"/oauth/revoke", 500, ``)

	// A failed revocation does not stop the uninstall.
	if err := f.p.Integrations().Uninstall(context.Background(), f.app, i); err != nil {
		t.Fatal(err)
	}
	req, _ := f.linear.Last("POST " + apiHost + "/oauth/revoke")
	if req == nil || req.Header.Get("Authorization") != "Bearer token" {
		t.Errorf("revoke request %v", req)
	}
}
