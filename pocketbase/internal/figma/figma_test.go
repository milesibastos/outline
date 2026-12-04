package figma

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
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
	apiHost   = "api.figma.test"
	figmaAPI  = "https://" + apiHost
)

func TestParseKey(t *testing.T) {
	for raw, want := range map[string]string{
		"https://www.figma.com/design/AbC123/My-File?node-id=1-2": "AbC123",
		"https://figma.com/board/Key/Board":                       "Key",
		"https://www.figma.com/make/Key":                          "Key",
		"https://WWW.Figma.com/design/Key/Upper":                  "Key",
		"https://www.figma.com/file/Key/Old":                      "",
		"https://www.figma.com/design/":                           "",
		"https://www.figma.com/design/../x":                       "",
		"https://www.figma.com/design/%2e%2e/x":                   "",
		"https://www.figma.com/design/./x":                        "",
		"https://example.com/design/Key":                          "",
	} {
		if got := parseKey(raw); got != want {
			t.Errorf("parseKey(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestRegisterNeedsCredentials(t *testing.T) {
	app := testutil.App(t)
	if p := Register(app, service.Deps{}.WithDefaults(app), Config{ClientSecret: "secret"}); p != nil || p.UnfurlProvider() != nil {
		t.Error("the plugin is on without a client id")
	}
}

type fixture struct {
	app     core.App
	handler http.Handler
	figma   *testutil.FakeHTTP
	jobs    *testutil.Jobs
	events  *testutil.Events
	p       *Plugin
	team    *core.Record
	user    *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, figma: &testutil.FakeHTTP{}, jobs: &testutil.Jobs{}, events: &testutil.Events{}}
	deps := service.Deps{
		Auth:      auth.Config{URL: baseURL, SecretKey: secretKey},
		SecretKey: secretKey,
		Content:   &content.Stub{},
		Jobs:      f.jobs,
		Events:    f.events,
	}.WithDefaults(app)
	events.Register(app, deps.Events, integrations.Audited...)
	integrations.Register(app, deps)
	f.p = Register(app, deps, Config{ClientID: "client", ClientSecret: "secret", CDNURL: "https://cdn.test", APIURL: figmaAPI, Client: f.figma.Client()})
	links.Register(app, deps, files.Config{SecretKey: "secret"}, f.p.UnfurlProvider())
	f.handler = testutil.Handler(t, app)
	f.team = testutil.Team(t, app, "Acme")
	f.user = testutil.User(t, app, f.team, "member@acme.test", "member")
	return f
}

// account is buildFigmaAccount: the user's linked Figma account, with a
// token that expires at expires.
func (f *fixture) account(t *testing.T, user *core.Record, token string, expires time.Time) *core.Record {
	t.Helper()
	data := map[string]any{"service": Service, "userId": user.Id, "teamId": f.team.Id, "token": token, "refreshToken": "refresh-" + token}
	data["expiresAt"], _ = types.ParseDateTime(expires)
	authn, err := integrations.SaveAuthentication(f.app, secretKey, data)
	if err != nil {
		t.Fatal(err)
	}
	return testutil.Save(t, f.app, integrations.Collection, map[string]any{
		"service": Service, "type": policy.IntegrationTypeLinkedAccount, "teamId": f.team.Id, "userId": user.Id, "authenticationId": authn.Id,
		"settings": map[string]any{"figma": settings{Account: account{ID: "123", Name: "owner", Email: "owner@example.com", AvatarURL: "https://example.com/avatar.png"}}},
	})
}

// state is the OAuth state the web app makes, with the nonce unless it is
// empty.
func (f *fixture) state(nonce string) string {
	s := map[string]string{"teamId": f.team.Id}
	if nonce != "" {
		s["nonce"] = nonce
	}
	raw, _ := json.Marshal(s)
	return string(raw)
}

func (f *fixture) callback(t *testing.T, user *core.Record, query url.Values) testutil.Response {
	t.Helper()
	c := testutil.NewClient(t, f.app, f.handler, user)
	c.Header.Set("Cookie", nonceCookie+"=nonce")
	return c.Get(callbackPath + "?" + query.Encode())
}

// Mirrors plugins/figma/server/api/figma.test.ts (#figma.callback).
func TestCallback(t *testing.T) {
	f := setup(t)

	// should reject callback when state nonce does not match cookie
	res := f.callback(t, f.user, url.Values{"state": {f.state("attacker-nonce")}, "code": {"123"}}).Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "state_mismatch" {
		t.Errorf("nonce mismatch %v", res.JSON)
	}

	// should reject callback when nonce is missing from state
	f.callback(t, f.user, url.Values{"state": {f.state("")}, "code": {"123"}}).Expect(t, http.StatusBadRequest)

	// should fail when state is not valid JSON
	f.callback(t, f.user, url.Values{"state": {"bad"}, "code": {"123"}}).Expect(t, http.StatusBadRequest)

	// A failed exchange lands on error=unknown.
	state := f.state("nonce")
	res = f.callback(t, f.user, url.Values{"state": {state}, "code": {"123"}}).Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath+"?error=unknown" {
		t.Errorf("failed exchange %s", loc)
	}
}

func TestCallbackLinksAccount(t *testing.T) {
	f := setup(t)
	f.figma.Set("POST "+apiHost+"/v1/oauth/token", 200, `{"access_token":"access","refresh_token":"refresh","expires_in":7776000}`)
	f.figma.Set("GET "+apiHost+"/v1/me", 200, `{"id":"42","handle":"ada","email":"ada@acme.test","img_url":"https://s3.figma.test/ada.png"}`)

	// A member links their own account: there is no admin check.
	res := f.callback(t, f.user, url.Values{"state": {f.state("nonce")}, "code": {"123"}}).Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath {
		t.Fatalf("redirected to %s", loc)
	}
	req, body := f.figma.Last("POST " + apiHost + "/v1/oauth/token")
	form, _ := url.ParseQuery(body)
	if req.Header.Get("Authorization") != "Basic Y2xpZW50OnNlY3JldA==" || form.Get("code") != "123" || form.Get("redirect_uri") != baseURL+callbackPath || form.Get("grant_type") != "authorization_code" || form.Has("client_secret") {
		t.Errorf("token request %v %s", req.Header, body)
	}
	if req, _ := f.figma.Last("GET " + apiHost + "/v1/me"); req.Header.Get("Authorization") != "Bearer access" {
		t.Errorf("account request %v", req.Header)
	}

	list, err := integrations.Find(f.app, Service, f.team.Id, nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("integrations %d %v", len(list), err)
	}
	i := list[0]
	var s struct {
		Figma settings `json:"figma"`
	}
	_ = i.UnmarshalJSONField("settings", &s)
	if s.Figma.Account != (account{ID: "42", Name: "ada", Email: "ada@acme.test", AvatarURL: "https://s3.figma.test/ada.png"}) || i.GetString("type") != policy.IntegrationTypeLinkedAccount || i.GetString("userId") != f.user.Id {
		t.Errorf("integration %v %v", i.Get("settings"), i.FieldsData())
	}
	if !f.events.Has("integrations.create") {
		t.Error("no integrations.create event")
	}
	authn, err := integrations.IntegrationAuthentication(f.app, secretKey, i)
	if err != nil || authn.Token != "access" || authn.RefreshToken != "refresh" || authn.Record.GetDateTime("expiresAt").IsZero() {
		t.Fatalf("authentication %+v %v", authn, err)
	}
	var got []string
	_ = authn.Record.UnmarshalJSONField("scopes", &got)
	if !reflect.DeepEqual(got, scopes) {
		t.Errorf("scopes %v", got)
	}
	want := integrations.LogoProps{IntegrationID: i.Id, LogoURL: "https://s3.figma.test/ada.png", SettingsPath: []string{"figma", "account", "avatarUrl"}}
	if jobs := f.jobs.Named(integrations.UploadLogoTask); len(jobs) != 1 || !reflect.DeepEqual(jobs[0], want) {
		t.Errorf("logo jobs %#v", jobs)
	}

	// The avatar copy is optional: failing to queue it keeps the link.
	f.p.deps.Jobs = failingJobs{}
	res = f.callback(t, f.user, url.Values{"state": {f.state("nonce")}, "code": {"123"}}).Expect(t, http.StatusFound)
	if loc := res.Header().Get("Location"); loc != settingsPath {
		t.Errorf("with a failing queue, redirected to %s", loc)
	}
	if list, err := integrations.Find(f.app, Service, f.team.Id, nil); err != nil || len(list) != 2 {
		t.Errorf("with a failing queue, integrations %d %v", len(list), err)
	}
}

// failingJobs fails to queue any task.
type failingJobs struct{}

func (failingJobs) Enqueue(core.App, string, any) error { return errors.New("queue is down") }

// Mirrors figma.test.ts (#integrations.info).
func TestIntegrationsInfo(t *testing.T) {
	f := setup(t)
	i := f.account(t, f.user, "token", time.Now().Add(time.Hour))
	res := testutil.NewClient(t, f.app, f.handler, f.user).Post("/api/integrations.info", map[string]any{"id": i.Id}).Expect(t, http.StatusOK)
	var body struct {
		Data struct {
			Settings struct {
				Figma settings `json:"figma"`
			} `json:"settings"`
		} `json:"data"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &body)
	if body.Data.Settings.Figma.Account.Email != "owner@example.com" {
		t.Errorf("settings %s", res.Body.String())
	}
}

func TestUnfurl(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	actor := policy.NewActor(f.user, f.team)
	const link = "https://www.figma.com/design/Key/My-File"

	// No linked account, or a link that is not a file: not this provider's.
	if u, err := f.p.unfurl(ctx, f.app, link, actor); u != nil || err != nil {
		t.Errorf("no account %v %v", u, err)
	}

	// Another user's account is not used.
	other := testutil.User(t, f.app, f.team, "other@acme.test", "member")
	f.account(t, other, "other", time.Now().Add(time.Hour))
	f.figma.Set("GET "+apiHost+"/v1/files/Key/meta", 200, `{"file":{"name":"My File","thumbnail_url":"https://s3.figma.test/thumb.png","creator":{"handle":"ada"}}}`)
	if u, err := f.p.unfurl(ctx, f.app, link, actor); u != nil || err != nil {
		t.Errorf("other user's account %v %v", u, err)
	}

	// The first of the user's accounts that can open the file is used; one
	// that cannot is skipped. Its token is refreshed first when it is about
	// to expire, and Figma keeps the refresh token.
	f.account(t, f.user, "no-access", time.Now().Add(time.Hour))
	mine := f.account(t, f.user, "old", time.Now().Add(time.Minute))
	f.figma.Set("POST "+apiHost+"/v1/oauth/refresh", 200, `{"access_token":"new","expires_in":7776000}`)
	f.figma.Handle("GET "+apiHost+"/v1/files/Key/meta", func(req *http.Request, _ string) testutil.FakeRoute {
		if req.Header.Get("Authorization") != "Bearer new" {
			return testutil.FakeRoute{Status: 403, Body: `{"status":403,"err":"Forbidden"}`}
		}
		return testutil.FakeRoute{Status: 200, Body: `{"file":{"name":"My File","thumbnail_url":"https://s3.figma.test/thumb.png","creator":{"handle":"ada"}}}`}
	})
	u, err := f.p.unfurl(ctx, f.app, link, actor)
	if err != nil {
		t.Fatal(err)
	}
	want := links.Unfurl{
		"type": present.UnfurlTypeURL, "url": link, "title": "My File", "description": "Created by ada",
		"thumbnailUrl": "https://s3.figma.test/thumb.png", "faviconUrl": "https://cdn.test/images/figma.png",
	}
	if !reflect.DeepEqual(u, want) {
		t.Errorf("unfurl\n got %v\nwant %v", u, want)
	}
	req, body := f.figma.Last("POST " + apiHost + "/v1/oauth/refresh")
	if form, _ := url.ParseQuery(body); req.Header.Get("Authorization") != "Basic Y2xpZW50OnNlY3JldA==" || form.Get("refresh_token") != "refresh-old" {
		t.Errorf("refresh request %v %s", req.Header, body)
	}
	authn, err := integrations.IntegrationAuthentication(f.app, secretKey, mine)
	if err != nil || authn.Token != "new" || authn.RefreshToken != "refresh-old" {
		t.Errorf("stored authentication %+v %v", authn, err)
	}

	// When no account can open the file, the link falls through.
	f.figma.Set("GET "+apiHost+"/v1/files/Other/meta", 404, `{"status":404}`)
	if u, err := f.p.unfurl(ctx, f.app, "https://www.figma.com/design/Other/x", actor); u != nil || err != nil {
		t.Errorf("no access %v %v", u, err)
	}

	// A rate limit or a server error is Figma's failure, not the account's,
	// so it is cached for a minute instead of falling through to a preview
	// cached for a day.
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway} {
		f.figma.Set("GET "+apiHost+"/v1/files/Busy/meta", status, `{}`)
		u, err := f.p.unfurl(ctx, f.app, "https://www.figma.com/design/Busy/x", actor)
		var unfurlErr *links.UnfurlError
		if u != nil || !errors.As(err, &unfurlErr) || unfurlErr.CacheExpiry != time.Minute {
			t.Errorf("status %d: %v %v", status, u, err)
		}
	}

	// A success without the file's metadata falls through.
	f.figma.Set("GET "+apiHost+"/v1/files/Empty/meta", 200, `{}`)
	if u, err := f.p.unfurl(ctx, f.app, "https://www.figma.com/design/Empty/x", actor); u != nil || err != nil {
		t.Errorf("no metadata %v %v", u, err)
	}

	// So does a success that is not JSON: Figma answered, so it is not
	// cached as unavailable.
	f.figma.Set("GET "+apiHost+"/v1/files/Page/meta", 200, `<html></html>`)
	if u, err := f.p.unfurl(ctx, f.app, "https://www.figma.com/design/Page/x", actor); u != nil || err != nil {
		t.Errorf("not JSON %v %v", u, err)
	}
}
