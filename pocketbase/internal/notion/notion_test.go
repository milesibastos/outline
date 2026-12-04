package notion

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const (
	baseURL   = "https://app.outline.test"
	secretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	apiHost   = "api.notion.test"
	tokenKey  = "POST " + apiHost + "/v1/oauth/token"
)

type fixture struct {
	app     core.App
	handler http.Handler
	notion  *testutil.FakeHTTP
	events  *testutil.Events
	team    *core.Record
	admin   *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, notion: &testutil.FakeHTTP{}, events: &testutil.Events{}}
	deps := service.Deps{
		Auth:      auth.Config{URL: baseURL, SecretKey: secretKey},
		SecretKey: secretKey,
		Content:   &content.Stub{},
		Jobs:      &testutil.Jobs{},
		Events:    f.events,
	}.WithDefaults(app)
	events.Register(app, deps.Events, integrations.Audited...)
	Register(app, deps, Config{ClientID: "client", ClientSecret: "secret", APIURL: "https://" + apiHost, HTTP: f.notion.Client()})
	f.handler = testutil.Handler(t, app)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	return f
}

// callback calls notion.callback as the user, with the nonce cookie.
func (f *fixture) callback(t *testing.T, user *core.Record, query url.Values, nonce string) testutil.Response {
	t.Helper()
	c := testutil.NewClient(t, f.app, f.handler, user)
	c.Header.Set("Cookie", nonceCookie+"="+nonce)
	return c.Get(callbackPath + "?" + query.Encode())
}

func TestRegisterNeedsCredentials(t *testing.T) {
	if (Config{ClientID: "id"}).Enabled() || (Config{ClientSecret: "secret"}).Enabled() {
		t.Error("the plugin is on without both credentials")
	}
}

// Mirrors the notion.callback tests of plugins/notion/server/api/notion.test.ts.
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

	// An error from Notion goes back to the import settings.
	res = f.callback(t, f.admin, url.Values{"state": {state}, "error": {"access_denied"}}, "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != "/settings/import?error=access_denied&service=notion" {
		t.Errorf("error redirect %s", loc)
	}

	// A failed exchange installs nothing.
	f.notion.Set(tokenKey, 400, `{"object":"error","status":400,"code":"invalid_grant","message":"Invalid code"}`)
	res = f.callback(t, f.admin, url.Values{"state": {state}, "code": {"123"}}, "nonce").Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != "/settings/import?error=unknown&service=notion" {
		t.Errorf("failed exchange %s", loc)
	}
	if list, err := integrations.Find(f.app, Service, f.team.Id, nil); err != nil || len(list) != 0 {
		t.Errorf("integrations after a failed exchange %d %v", len(list), err)
	}
}

func TestCallbackInstalls(t *testing.T) {
	f := setup(t)
	f.notion.Set(tokenKey, 200, `{"access_token":"secret-token","bot_id":"bot","workspace_id":"ws-1","workspace_name":"Acme Notion","workspace_icon":"not an icon"}`)
	state := `{"teamId":"` + f.team.Id + `","nonce":"nonce"}`
	res := f.callback(t, f.admin, url.Values{"state": {state}, "code": {"123"}}, "nonce").Expect(t, http.StatusFound)

	list, err := integrations.Find(f.app, Service, f.team.Id, nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("integrations %d %v", len(list), err)
	}
	i := list[0]
	if loc := res.Header().Get("Location"); loc != "/settings/import?integrationId="+i.Id+"&service=notion&success=" {
		t.Errorf("redirected to %s", loc)
	}

	req, body := f.notion.Last(tokenKey)
	var sent map[string]string
	_ = json.Unmarshal([]byte(body), &sent)
	if sent["code"] != "123" || sent["grant_type"] != "authorization_code" || sent["redirect_uri"] != baseURL+callbackPath {
		t.Errorf("token request %s", body)
	}
	if got := req.Header.Get("Authorization"); got != "Basic "+base64.StdEncoding.EncodeToString([]byte("client:secret")) {
		t.Errorf("token request authorization %q", got)
	}

	// The icon is neither a URL nor an emoji, so it is left out.
	var settings map[string]any
	_ = i.UnmarshalJSONField("settings", &settings)
	want := map[string]any{"externalWorkspace": map[string]any{"id": "ws-1", "name": "Acme Notion"}}
	if b1, b2 := mustJSON(settings), mustJSON(want); b1 != b2 || i.GetString("type") != policy.IntegrationTypeImport || i.GetString("userId") != f.admin.Id {
		t.Errorf("integration %s", b1)
	}
	authn, err := integrations.IntegrationAuthentication(f.app, secretKey, i)
	if err != nil || authn.Token != "secret-token" || authn.Record.GetString("service") != Service {
		t.Fatalf("authentication %+v %v", authn, err)
	}
	if !f.events.Has("integrations.create") {
		t.Error("no integrations.create event")
	}
}

func TestWorkspaceIcon(t *testing.T) {
	icon := func(s string) *accessToken { return &accessToken{WorkspaceIcon: &s} }
	for in, want := range map[string]string{
		"https://s3.notion.test/icon.png": "https://s3.notion.test/icon.png",
		"🚀":                               "🚀",
		"Acme 🇧🇷":                         "Acme 🇧🇷",
		"▶️":                              "▶️",
		"ℹ️":                              "ℹ️",
		"#️⃣":                             "#️⃣",
		"A":                               "",
		"javascript:alert(1)":             "",
		"/relative.png":                   "",
	} {
		if got := icon(in).workspaceIcon(); got != want {
			t.Errorf("workspaceIcon(%q) = %q, want %q", in, got, want)
		}
	}
	if got := (&accessToken{}).workspaceIcon(); got != "" {
		t.Errorf("no icon = %q", got)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
