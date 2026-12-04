package slack

// Mirrors plugins/slack/server/auth/slack.test.ts (#slack.post), with the
// integrations each OAuth flow saves.

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// connect calls /auth/slack.post as user (anonymous when nil) with the
// query and the nonce cookie, when not empty.
func (f *fixture) connect(t *testing.T, user *core.Record, query url.Values, nonce string) testutil.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/auth/slack.post?"+query.Encode(), nil)
	if user != nil {
		req.Header.Set("Authorization", "Bearer "+testutil.Session(t, f.app, user))
	}
	if nonce != "" {
		req.AddCookie(&http.Cookie{Name: nonceCookie, Value: nonce})
	}
	return testutil.Serve(f.handler, req)
}

func state(t *testing.T, s map[string]any) string {
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestConnectValidation(t *testing.T) {
	f := setup(t)

	// should fail with status 400 bad request if query param state is not valid
	f.connect(t, f.user, url.Values{"state": {"{}"}, "code": {"123"}}, "").Expect(t, http.StatusBadRequest)

	// should fail with status 400 bad request if query param state is not JSON
	res := f.connect(t, f.user, url.Values{"state": {"bad"}, "code": {"123"}}, "").Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "Invalid state" {
		t.Fatalf("unexpected error %v", res.JSON)
	}

	// should fail with status 400 bad request when both code and error are missing in query params
	res = f.connect(t, nil, url.Values{"state": {"182d14d5-0dbd-4521-ac52-25484c25c96e"}}, "").Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "query: one of code or error is required" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	f.connect(t, nil, url.Values{"state": {"x"}, "code": {"1"}, "error": {"denied"}}, "").Expect(t, http.StatusBadRequest)
}

func TestConnectRejectsNonceMismatch(t *testing.T) {
	f := setup(t)

	// should reject callback when state nonce does not match cookie
	s := state(t, map[string]any{"type": "linkedAccount", "teamId": f.team.Id, "nonce": "attacker-nonce"})
	res := f.connect(t, f.user, url.Values{"state": {s}, "code": {"123"}}, "real-nonce").Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "state_mismatch" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	if !strings.Contains(res.Header().Get("Set-Cookie"), nonceCookie+"=;") {
		t.Fatalf("expected the nonce cookie cleared, got %q", res.Header().Get("Set-Cookie"))
	}

	// should reject callback when nonce is missing from state
	s = state(t, map[string]any{"type": "linkedAccount", "teamId": f.team.Id})
	res = f.connect(t, f.user, url.Values{"state": {s}, "code": {"123"}}, "real-nonce").Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "state_mismatch" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	if n, _ := f.app.CountRecords("integrations"); n != 0 {
		t.Fatalf("expected no integration, got %d", n)
	}
}

// oauthAccessResponse makes Slack's oauth.access answer with a token for
// an incoming webhook.
func (f *fixture) oauthAccessResponse() {
	f.slack.responses["https://slack.com/api/oauth.access"] = `{
		"ok": true, "access_token": "xoxp-token", "scope": "identify,commands,incoming-webhook",
		"team_id": "TSLACK", "user_id": "USLACK",
		"incoming_webhook": {"url": "https://hooks.slack.com/services/T/B/x", "channel": "#general", "channel_id": "C1"}
	}`
}

func (f *fixture) onlyIntegration(t *testing.T) *core.Record {
	t.Helper()
	recs, err := f.app.FindAllRecords("integrations")
	if err != nil || len(recs) != 1 {
		t.Fatalf("expected one integration, got %d (%v)", len(recs), err)
	}
	return recs[0]
}

func TestConnectPost(t *testing.T) {
	f := setup(t)
	f.oauthAccessResponse()
	admin := f.member(t, map[string]any{"role": "admin"})
	query := url.Values{"code": {"the-code"}, "state": {state(t, map[string]any{
		"type": "post", "teamId": f.team.Id, "nonce": "n1", "collectionId": f.open.Id,
	})}}

	// A member may not connect the workspace.
	f.connect(t, f.user, query, "n1").Expect(t, http.StatusForbidden)

	res := f.connect(t, admin, query, "n1").Expect(t, http.StatusFound)
	if res.Header().Get("Location") != "/settings/integrations/slack" {
		t.Fatalf("unexpected redirect %q", res.Header().Get("Location"))
	}
	i := f.onlyIntegration(t)
	var settings map[string]any
	_ = i.UnmarshalJSONField("settings", &settings)
	if i.GetString("type") != "post" || i.GetString("outlineCollectionId") != f.open.Id || i.GetString("userId") != admin.Id ||
		settings["url"] != "https://hooks.slack.com/services/T/B/x" || settings["channel"] != "#general" || settings["channelId"] != "C1" ||
		i.GetString("events") != `["documents.update","documents.publish"]` {
		t.Fatalf("unexpected integration %v", i.FieldsData())
	}
	token, err := integrations.AuthenticationToken(f.app, secretKey, i.GetString("authenticationId"))
	if err != nil || token != "xoxp-token" {
		t.Fatalf("expected the encrypted token, got %q (%v)", token, err)
	}

	// The code is exchanged with the client credentials in a Basic header.
	sent := f.slack.sent("https://slack.com/api/oauth.access")
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("client-id:client-secret"))
	if len(sent) != 1 || sent[0].header.Get("Authorization") != basic || strings.Contains(sent[0].body, "client_secret") ||
		!strings.Contains(sent[0].body, "code=the-code") || !strings.Contains(sent[0].body, url.QueryEscape(baseURL+"/auth/slack.post")) {
		t.Fatalf("unexpected oauth.access request %v", sent)
	}
}

func TestConnectPostWithCollectionSlug(t *testing.T) {
	f := setup(t)
	f.oauthAccessResponse()
	admin := f.member(t, map[string]any{"role": "admin"})
	query := url.Values{"code": {"c"}, "state": {state(t, map[string]any{
		"type": "post", "teamId": f.team.Id, "nonce": "n1", "collectionId": "engineering-" + f.open.GetString("urlId"),
	})}}
	f.connect(t, admin, query, "n1").Expect(t, http.StatusFound)
	if i := f.onlyIntegration(t); i.GetString("outlineCollectionId") != f.open.Id {
		t.Fatalf("expected the collection's id saved, got %q", i.GetString("outlineCollectionId"))
	}
}

func TestConnectPostNeedsReadableCollection(t *testing.T) {
	f := setup(t)
	f.oauthAccessResponse()
	admin := f.member(t, map[string]any{"role": "admin"})
	query := func(collectionID string) url.Values {
		s := map[string]any{"type": "post", "teamId": f.team.Id, "nonce": "n1"}
		if collectionID != "" {
			s["collectionId"] = collectionID
		}
		return url.Values{"code": {"c"}, "state": {state(t, s)}}
	}
	res := f.connect(t, admin, query(""), "n1").Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "collectionId is required" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	other := f.collection(t, "Other", map[string]any{"teamId": testutil.Team(t, f.app, "Other").Id})
	f.connect(t, admin, query(other.Id), "n1").Expect(t, http.StatusForbidden)
	if len(f.slack.sent("https://slack.com/api/oauth.access")) != 0 {
		t.Fatal("expected no code exchange")
	}
}

func TestConnectCommandAndLinkedAccount(t *testing.T) {
	f := setup(t)
	f.oauthAccessResponse()
	admin := f.member(t, map[string]any{"role": "admin"})
	f.connect(t, admin, url.Values{"code": {"c"}, "state": {state(t, map[string]any{
		"type": "command", "teamId": f.team.Id, "nonce": "n1",
	})}}, "n1").Expect(t, http.StatusFound)
	command := f.onlyIntegration(t)
	if command.GetString("type") != "command" || command.GetString("settings") != `{"serviceTeamId":"TSLACK"}` || command.GetString("authenticationId") == "" {
		t.Fatalf("unexpected command integration %v", command.FieldsData())
	}

	// Any member may link their own Slack account, and no token is kept.
	f.connect(t, f.user, url.Values{"code": {"c"}, "state": {state(t, map[string]any{
		"type": "linkedAccount", "teamId": f.team.Id, "nonce": "n2",
	})}}, "n2").Expect(t, http.StatusFound)
	linked, err := f.app.FindFirstRecordByFilter("integrations", "type = 'linkedAccount'")
	if err != nil {
		t.Fatal(err)
	}
	if linked.GetString("userId") != f.user.Id || linked.GetString("authenticationId") != "" ||
		linked.GetString("settings") != `{"slack":{"serviceTeamId":"TSLACK","serviceUserId":"USLACK"}}` {
		t.Fatalf("unexpected linked account %v", linked.FieldsData())
	}
	if n, _ := f.app.CountRecords("authentications"); n != 1 {
		t.Fatalf("expected one authentication, got %d", n)
	}

	// An unknown type is refused, and Slack's errors fail the request.
	f.connect(t, admin, url.Values{"code": {"c"}, "state": {state(t, map[string]any{"type": "embed", "nonce": "n3"})}}, "n3").
		Expect(t, http.StatusBadRequest)
	f.slack.responses["https://slack.com/api/oauth.access"] = `{"ok": false, "error": "invalid_code"}`
	res := f.connect(t, admin, url.Values{"code": {"c"}, "state": {state(t, map[string]any{"type": "command", "nonce": "n4"})}}, "n4").
		Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "invalid_code" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	if n, _ := f.app.CountRecords("integrations", dbx.HashExp{"type": "command"}); n != 1 {
		t.Fatalf("expected no new integration, got %d", n)
	}
}

func TestConnectErrorAndApexRedirect(t *testing.T) {
	f := setup(t)

	// Slack's error is shown on the settings page.
	s := state(t, map[string]any{"type": "command", "teamId": f.team.Id, "nonce": "n1"})
	res := f.connect(t, f.user, url.Values{"error": {"access_denied"}, "state": {s}}, "").Expect(t, http.StatusFound)
	if res.Header().Get("Location") != "/settings/integrations/slack?error=access_denied" {
		t.Fatalf("unexpected redirect %q", res.Header().Get("Location"))
	}

	// Slack's error is escaped in the settings page's query.
	res = f.connect(t, f.user, url.Values{"error": {"a&b=c"}, "state": {s}}, "").Expect(t, http.StatusFound)
	if res.Header().Get("Location") != "/settings/integrations/slack?error=a%26b%3Dc" {
		t.Fatalf("unexpected redirect %q", res.Header().Get("Location"))
	}

	// Without a session the user is sent to their workspace to finish.
	res = f.connect(t, nil, url.Values{"code": {"c"}, "state": {s}}, "").Expect(t, http.StatusOK)
	if !strings.Contains(res.Body.String(), baseURL+"/auth/slack.post?code=c") {
		t.Fatalf("expected a redirect on the client to the workspace, got %s", res.Body.String())
	}

	// On the workspace's own host there is no session to send them to, so
	// they sign in rather than loop.
	req := httptest.NewRequest(http.MethodGet, "/auth/slack.post?"+url.Values{"code": {"c"}, "state": {s}}.Encode(), nil)
	req.Host = "app.outline.dev"
	res = testutil.Serve(f.handler, req).Expect(t, http.StatusFound)
	if res.Header().Get("Location") != "/" {
		t.Fatalf("unexpected redirect %q", res.Header().Get("Location"))
	}

	// Without a workspace in the state, the settings page shows an error.
	for _, raw := range []string{"bad", state(t, map[string]any{"type": "command"}), state(t, map[string]any{"teamId": "00000000-0000-4000-8000-000000000000"})} {
		res = f.connect(t, nil, url.Values{"code": {"c"}, "state": {raw}}, "").Expect(t, http.StatusFound)
		if res.Header().Get("Location") != "/settings/integrations/slack?error=unauthenticated" {
			t.Fatalf("unexpected redirect %q", res.Header().Get("Location"))
		}
	}
}
