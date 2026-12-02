package slack

// Mirrors plugins/slack/server/api/hooks.test.ts and
// plugins/slack/server/auth/slack.test.ts.

import (
	"encoding/json"
	"fmt"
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
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
)

const (
	secretKey         = "0000000000000000000000000000000000000000000000000000000000000001"
	verificationToken = "verification-token"
	baseURL           = "https://app.outline.dev"
)

// fakeSlack stands in for Slack's API and incoming webhooks: it answers
// each URL with a JSON body and records the requests.
type fakeSlack struct {
	mu        sync.Mutex
	responses map[string]string
	requests  []fakeRequest
}

type fakeRequest struct {
	url    string
	header http.Header
	body   string
}

func (s *fakeSlack) RoundTrip(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	u := req.URL.String()
	s.requests = append(s.requests, fakeRequest{u, req.Header.Clone(), string(body)})
	res, ok := s.responses[u]
	if !ok {
		res = `{"ok":true}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(res)), Request: req}, nil
}

// sent returns the requests to url.
func (s *fakeSlack) sent(url string) []fakeRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []fakeRequest
	for _, r := range s.requests {
		if r.url == url {
			out = append(out, r)
		}
	}
	return out
}

type fixture struct {
	app     core.App
	handler http.Handler
	slack   *fakeSlack
	p       *plugin

	team     *core.Record
	provider *core.Record
	user     *core.Record
	open     *core.Record
}

var urlIDs int

func setup(t *testing.T) *fixture { return setupWith(t, nil) }

// setupWith is setup with the plugin's config changed by configure.
func setupWith(t *testing.T, configure func(*Config)) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, slack: &fakeSlack{responses: map[string]string{}}}
	deps := service.Deps{
		Auth:      auth.Config{URL: baseURL, SecretKey: secretKey},
		SecretKey: secretKey,
		Content:   &content.Stub{},
	}.WithDefaults(app)
	cfg := Config{
		ClientID: "client-id", ClientSecret: "client-secret", VerificationToken: verificationToken,
		Client: &http.Client{Transport: f.slack},
	}
	if configure != nil {
		configure(&cfg)
	}
	f.p = newPlugin(app, deps, jobs.New(app, jobs.Config{}), cfg)
	f.handler = testutil.Handler(t, app)

	f.team = testutil.Team(t, app, "Acme")
	f.provider = testutil.Save(t, app, "authentication_providers", map[string]any{
		"name": "slack", "providerId": "T" + f.team.Id[:8], "teamId": f.team.Id, "enabled": true,
	})
	f.user = f.member(t, nil)
	f.open = f.collection(t, "Engineering", map[string]any{"urlId": "eng0000001", "permission": "read_write", "color": "#FF0000"})
	return f
}

// member is buildUser: a member of the team who signs in with Slack.
func (f *fixture) member(t *testing.T, extra map[string]any) *core.Record {
	t.Helper()
	urlIDs++
	data := map[string]any{"name": fmt.Sprintf("User %d", urlIDs), "email": fmt.Sprintf("user%d@acme.test", urlIDs), "teamId": f.team.Id, "role": "member"}
	for k, v := range extra {
		data[k] = v
	}
	u := testutil.Save(t, f.app, "users", data)
	testutil.Save(t, f.app, "user_authentications", map[string]any{
		"userId": u.Id, "authenticationProviderId": f.provider.Id, "providerId": slackUserID(u),
	})
	return u
}

// collection is buildCollection: a private collection of the team unless
// extra sets a permission.
func (f *fixture) collection(t *testing.T, name string, extra map[string]any) *core.Record {
	t.Helper()
	urlIDs++
	data := map[string]any{"name": name, "urlId": fmt.Sprintf("col%07d", urlIDs), "teamId": f.team.Id, "createdById": f.user.Id}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "collections", data)
}

func slackUserID(u *core.Record) string { return "U" + u.Id[:8] }
func (f *fixture) slackTeamID() string  { return f.provider.GetString("providerId") }

// doc is buildDocument, in the open collection unless extra names another.
func (f *fixture) doc(t *testing.T, user *core.Record, title string, extra map[string]any) *core.Record {
	t.Helper()
	urlIDs++
	data := map[string]any{
		"title": title, "urlId": fmt.Sprintf("doc%07d", urlIDs), "teamId": user.GetString("teamId"),
		"outlineCollectionId": f.open.Id, "createdById": user.Id, "lastModifiedById": user.Id,
		"publishedAt": types.NowDateTime(),
		"content":     `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"First line"}]},{"type":"paragraph","content":[{"type":"text","text":"Second line"}]}]}`,
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "documents", data)
}

func docURL(doc *core.Record) string {
	return urls.DocumentPath(doc.GetString("title"), doc.GetString("urlId"))
}

// integration is a Slack integration of the user, with an authentication
// holding token unless the type is linkedAccount.
func (f *fixture) integration(t *testing.T, user *core.Record, typ, token string, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"service": "slack", "type": typ, "teamId": user.GetString("teamId"), "userId": user.Id}
	if token != "" {
		enc, err := vault.Encrypt(secretKey, token)
		if err != nil {
			t.Fatal(err)
		}
		a := testutil.Save(t, f.app, "authentications", map[string]any{
			"service": "slack", "userId": user.Id, "teamId": user.GetString("teamId"), "token": enc,
		})
		data["authenticationId"] = a.Id
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "integrations", data)
}

// post sends a hook request as Slack does, form encoded.
func (f *fixture) post(t *testing.T, path string, form map[string]string) testutil.Response {
	t.Helper()
	values := url.Values{}
	for k, v := range form {
		values.Set(k, v)
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return f.serve(t, req)
}

// postJSON sends a hook request with a JSON body, as Slack's Events API does.
func (f *fixture) postJSON(t *testing.T, path string, body any) testutil.Response {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	return f.serve(t, req)
}

func (f *fixture) serve(t *testing.T, req *http.Request) testutil.Response {
	t.Helper()
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	res := testutil.Response{ResponseRecorder: rec}
	_ = json.Unmarshal(rec.Body.Bytes(), &res.JSON)
	return res
}

// --- hooks.unfurl --------------------------------------------------------------

func (f *fixture) unfurl(t *testing.T, user *core.Record, link string) testutil.Response {
	return f.postJSON(t, "/api/hooks.unfurl", map[string]any{
		"token": verificationToken, "team_id": f.slackTeamID(), "api_app_id": "A12345678",
		"event": map[string]any{
			"type": "link_shared", "channel": "C12345678", "user": slackUserID(user), "message_ts": "123456789.9875",
			"links": []any{map[string]any{"domain": "app.outline.dev", "url": link}},
		},
	})
}

// unfurled returns the chat.unfurl calls: their bearer token and body.
func (f *fixture) unfurled(t *testing.T) (tokens []string, bodies []map[string]any) {
	t.Helper()
	for _, r := range f.slack.sent("https://slack.com/api/chat.unfurl") {
		var body map[string]any
		if err := json.Unmarshal([]byte(r.body), &body); err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, strings.TrimPrefix(r.header.Get("Authorization"), "Bearer "))
		bodies = append(bodies, body)
	}
	return tokens, bodies
}

func TestUnfurlReturnsDocumentsWithMatchingSSOUser(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "Unfurled document", nil)
	f.integration(t, f.user, "command", "command-token", nil)

	f.unfurl(t, f.user, baseURL+docURL(doc)).Expect(t, http.StatusOK)
	tokens, bodies := f.unfurled(t)
	if len(tokens) != 1 || tokens[0] != "command-token" {
		t.Fatalf("expected one chat.unfurl with the command token, got %v", tokens)
	}
	u := bodies[0]["unfurls"].(map[string]any)[baseURL+docURL(doc)].(map[string]any)
	if u["title"] != "Unfurled document" || u["text"] != "Second line" || u["color"] != "#FF0000" {
		t.Fatalf("unexpected unfurl %v", u)
	}
	if bodies[0]["channel"] != "C12345678" || bodies[0]["ts"] != "123456789.9875" {
		t.Fatalf("unexpected chat.unfurl body %v", bodies[0])
	}
}

func TestUnfurlComment(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "Commented", nil)
	f.integration(t, f.user, "command", "command-token", nil)
	comment := testutil.Save(t, f.app, "comments", map[string]any{
		"documentId": doc.Id, "createdById": f.user.Id,
		"data": `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Nice work"}]}]}`,
	})
	other := testutil.Save(t, f.app, "comments", map[string]any{
		"documentId": f.doc(t, f.user, "Other", nil).Id, "createdById": f.user.Id, "data": content.EmptyDoc,
	})

	link := baseURL + docURL(doc) + "?commentId=" + comment.Id
	otherLink := baseURL + docURL(doc) + "?commentId=" + other.Id
	f.unfurl(t, f.user, link).Expect(t, http.StatusOK)
	f.unfurl(t, f.user, otherLink).Expect(t, http.StatusOK)
	_, bodies := f.unfurled(t)
	u := bodies[0]["unfurls"].(map[string]any)[link].(map[string]any)
	if u["title"] != "Comment by "+f.user.GetString("name")+" on “Commented”" || u["text"] != "Nice work" {
		t.Fatalf("unexpected comment unfurl %v", u)
	}
	if len(bodies[1]["unfurls"].(map[string]any)) != 0 {
		t.Fatalf("a comment of another document must not unfurl, got %v", bodies[1])
	}
}

func TestUnfurlSkipsSuspendedUser(t *testing.T) {
	f := setup(t)
	user := f.member(t, map[string]any{"suspendedAt": types.NowDateTime()})
	doc := f.doc(t, user, "Doc", nil)
	f.integration(t, user, "command", "command-token", nil)

	f.unfurl(t, user, baseURL+docURL(doc))
	if tokens, _ := f.unfurled(t); len(tokens) != 0 {
		t.Fatal("expected no unfurl for a suspended user")
	}
}

func TestUnfurlUsesCommandTokenWhenPostIntegrationExists(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "Doc", nil)
	f.integration(t, f.user, "command", "command-token", nil)
	f.integration(t, f.user, "post", "post-token", nil)

	f.unfurl(t, f.user, baseURL+docURL(doc)).Expect(t, http.StatusOK)
	if tokens, _ := f.unfurled(t); len(tokens) != 1 || tokens[0] != "command-token" {
		t.Fatalf("expected the command token, got %v", tokens)
	}
}

func TestUnfurlUsesNewestCommandIntegration(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "Doc", nil)
	f.integration(t, f.user, "command", "old-token", map[string]any{"createdAt": types.NowDateTime().Add(-time.Hour)})
	f.integration(t, f.user, "command", "new-token", nil)

	f.unfurl(t, f.user, baseURL+docURL(doc)).Expect(t, http.StatusOK)
	if tokens, _ := f.unfurled(t); len(tokens) != 1 || tokens[0] != "new-token" {
		t.Fatalf("expected the newest command token, got %v", tokens)
	}
}

func TestUnfurlNeedsCommandIntegration(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "Doc", nil)
	f.integration(t, f.user, "post", "post-token", nil)
	f.unfurl(t, f.user, baseURL+docURL(doc))

	// should not unfurl when the command integration is deleted
	f.integration(t, f.user, "command", "command-token", map[string]any{"deletedAt": types.NowDateTime()})
	f.unfurl(t, f.user, baseURL+docURL(doc))
	if tokens, _ := f.unfurled(t); len(tokens) != 0 {
		t.Fatalf("expected no unfurl, got %v", tokens)
	}
}

func TestUnfurlSkipsCommandIntegrationWithoutAuthentication(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "Doc", nil)
	f.integration(t, f.user, "command", "old-token", map[string]any{"createdAt": types.NowDateTime().Add(-time.Hour)})
	f.integration(t, f.user, "command", "", nil)

	f.unfurl(t, f.user, baseURL+docURL(doc)).Expect(t, http.StatusOK)
	if tokens, _ := f.unfurled(t); len(tokens) != 1 || tokens[0] != "old-token" {
		t.Fatalf("expected the token of the integration with an authentication, got %v", tokens)
	}
}

func TestUnfurlCommentOfDeletedAuthor(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "Commented", nil)
	f.integration(t, f.user, "command", "command-token", nil)
	author := f.member(t, map[string]any{"deletedAt": types.NowDateTime()})
	comment := testutil.Save(t, f.app, "comments", map[string]any{
		"documentId": doc.Id, "createdById": author.Id, "data": content.EmptyDoc,
	})

	link := baseURL + docURL(doc) + "?commentId=" + comment.Id
	f.unfurl(t, f.user, link).Expect(t, http.StatusOK)
	_, bodies := f.unfurled(t)
	u := bodies[0]["unfurls"].(map[string]any)[link].(map[string]any)
	if u["title"] != "Comment by "+author.GetString("name")+" on “Commented”" {
		t.Fatalf("expected the deleted author's name, got %v", u)
	}
}

func TestUnfurlSkipsUnreadableDocuments(t *testing.T) {
	f := setup(t)
	f.integration(t, f.user, "command", "command-token", nil)
	owner := f.member(t, nil)
	private := f.collection(t, "Private", map[string]any{"createdById": owner.Id})
	secret := f.doc(t, owner, "Secret", map[string]any{"outlineCollectionId": private.Id})

	f.unfurl(t, f.user, baseURL+docURL(secret)).Expect(t, http.StatusOK)
	if _, bodies := f.unfurled(t); len(bodies[0]["unfurls"].(map[string]any)) != 0 {
		t.Fatalf("expected no unfurls, got %v", bodies[0])
	}
}

func TestUnfurlChallengeAndToken(t *testing.T) {
	f := setup(t)
	res := f.postJSON(t, "/api/hooks.unfurl", map[string]any{"challenge": "abc"}).Expect(t, http.StatusOK)
	if res.JSON["challenge"] != "abc" {
		t.Fatalf("expected the challenge echoed, got %v", res.JSON)
	}
	f.postJSON(t, "/api/hooks.unfurl", map[string]any{
		"token": "wrong", "team_id": "T1",
		"event": map[string]any{"channel": "C1", "message_ts": "1", "user": "U1", "links": []any{}},
	}).Expect(t, http.StatusUnauthorized)
	f.postJSON(t, "/api/hooks.unfurl", map[string]any{"token": verificationToken}).Expect(t, http.StatusBadRequest)
}

// --- hooks.slack -----------------------------------------------------------

func (f *fixture) command(t *testing.T, userID, teamID, text string) testutil.Response {
	return f.post(t, "/api/hooks.slack", map[string]string{
		"token": verificationToken, "user_id": userID, "team_id": teamID, "text": text,
	})
}

func attachments(res testutil.Response) []map[string]any {
	list, _ := res.JSON["attachments"].([]any)
	out := make([]map[string]any, len(list))
	for i, a := range list {
		out[i], _ = a.(map[string]any)
	}
	return out
}

func TestCommandReturnsNoMatches(t *testing.T) {
	f := setup(t)
	res := f.command(t, slackUserID(f.user), f.slackTeamID(), "dsfkndfskndsfkn").Expect(t, http.StatusOK)
	if _, ok := res.JSON["attachments"]; ok {
		t.Fatalf("expected no attachments, got %v", res.JSON)
	}
	if res.JSON["text"] != "No results for “dsfkndfskndsfkn”" {
		t.Fatalf("unexpected text %v", res.JSON["text"])
	}
}

func TestCommandReturnsSummaryWhenQueryIsInTitle(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "This title contains a search term", nil)
	res := f.command(t, slackUserID(f.user), f.slackTeamID(), "contains").Expect(t, http.StatusOK)
	a := attachments(res)
	if len(a) != 1 || a[0]["title"] != doc.GetString("title") || a[0]["text"] != "Second line" {
		t.Fatalf("unexpected attachments %v", a)
	}
	if a[0]["title_link"] != baseURL+docURL(doc) ||
		a[0]["footer"] != "Engineering" || a[0]["color"] != "#FF0000" || a[0]["callback_id"] != doc.Id {
		t.Fatalf("unexpected attachment %v", a[0])
	}
	if res.JSON["text"] != "This is what we found for “contains”" {
		t.Fatalf("unexpected text %v", res.JSON["text"])
	}
	if _, ok := a[0]["actions"]; ok {
		t.Fatal("expected no actions without SLACK_MESSAGE_ACTIONS")
	}
}

func TestCommandReturnsResultsForRegexLikeQuery(t *testing.T) {
	f := setup(t)
	f.doc(t, f.user, "This title contains a search term", nil)
	res := f.command(t, slackUserID(f.user), f.slackTeamID(), "*contains").Expect(t, http.StatusOK)
	if len(attachments(res)) != 1 {
		t.Fatalf("expected one result, got %v", res.JSON)
	}
}

func TestCommandReturnsSnippetWhenQueryIsInText(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "Doc", map[string]any{"text": "This title contains a search term"})
	res := f.command(t, slackUserID(f.user), f.slackTeamID(), "contains").Expect(t, http.StatusOK)
	a := attachments(res)
	if len(a) != 1 || a[0]["title"] != doc.GetString("title") || !strings.Contains(a[0]["text"].(string), "This title *contains* a search") {
		t.Fatalf("unexpected attachments %v", a)
	}
}

func TestCommandSavesSearchQuery(t *testing.T) {
	f := setup(t)
	f.command(t, slackUserID(f.user), f.slackTeamID(), "contains").Expect(t, http.StatusOK)
	var rows []struct {
		Results int    `db:"results"`
		Source  string `db:"source"`
	}
	err := f.app.DB().Select("results", "source").From("search_queries").
		Where(dbx.HashExp{"teamId": f.team.Id, "query": "contains"}).All(&rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Results != 0 || rows[0].Source != "slack" {
		t.Fatalf("unexpected search queries %v", rows)
	}
}

func TestCommandHelp(t *testing.T) {
	f := setup(t)
	for _, text := range []string{"help", ""} {
		res := f.command(t, slackUserID(f.user), f.slackTeamID(), text).Expect(t, http.StatusOK)
		if !strings.Contains(res.JSON["text"].(string), "How to use") {
			t.Fatalf("expected the help text for %q, got %v", text, res.JSON)
		}
	}
}

func TestCommandForUnknownUser(t *testing.T) {
	f := setup(t)
	// An unpublished document is not returned.
	f.doc(t, f.user, "Draft", map[string]any{"text": "This title contains a search term", "publishedAt": ""})
	res := f.command(t, "unknown-slack-user-id", f.slackTeamID(), "contains").Expect(t, http.StatusOK)
	blocks, _ := res.JSON["blocks"].([]any)
	if res.JSON["response_type"] != "ephemeral" || len(blocks) != 1 {
		t.Fatalf("unexpected response %v", res.JSON)
	}
	text := blocks[0].(map[string]any)["text"].(map[string]any)["text"].(string)
	if !strings.Contains(text, "It looks like you haven’t linked your Outline account to Slack yet") ||
		!strings.Contains(text, "<"+baseURL+"/settings/integrations/slack|Link your account>") {
		t.Fatalf("unexpected text %q", text)
	}

	// Without a workspace for the Slack team, the link is not given.
	res = f.command(t, "unknown-slack-user-id", "unknown-team", "contains").Expect(t, http.StatusOK)
	text = res.JSON["blocks"].([]any)[0].(map[string]any)["text"].(map[string]any)["text"].(string)
	if !strings.Contains(text, "Link your account in Outline settings to search from Slack") {
		t.Fatalf("unexpected text %q", text)
	}
}

func TestCommandForSuspendedUser(t *testing.T) {
	f := setup(t)
	user := f.member(t, map[string]any{"suspendedAt": types.NowDateTime()})
	f.doc(t, user, "This title contains a search term", nil)
	res := f.command(t, slackUserID(user), f.slackTeamID(), "contains").Expect(t, http.StatusOK)
	if res.JSON["response_type"] != "ephemeral" || res.JSON["attachments"] != nil || strings.Contains(res.Body.String(), "This title contains") {
		t.Fatalf("unexpected response %v", res.JSON)
	}
}

func TestCommandWithLinkedAccount(t *testing.T) {
	f := setup(t)
	settings := map[string]any{"slack": map[string]any{"serviceTeamId": "TLINKED", "serviceUserId": "ULINKED"}}

	// should not match a suspended linked account
	suspended := f.member(t, map[string]any{"suspendedAt": types.NowDateTime()})
	f.integration(t, suspended, "linkedAccount", "", map[string]any{"settings": settings})
	res := f.command(t, "ULINKED", "TLINKED", "contains").Expect(t, http.StatusOK)
	if !strings.Contains(res.Body.String(), "haven’t linked") {
		t.Fatalf("expected the not linked reply, got %v", res.JSON)
	}
	if !strings.Contains(res.Body.String(), "/settings/integrations/slack|") {
		t.Fatal("expected the workspace of the linked account to be found")
	}

	// A linked account of an active user searches as that user.
	f.integration(t, f.user, "linkedAccount", "", map[string]any{"settings": settings})
	f.doc(t, f.user, "This title contains a search term", nil)
	if a := attachments(f.command(t, "ULINKED", "TLINKED", "contains").Expect(t, http.StatusOK)); len(a) != 1 {
		t.Fatalf("expected a result for the linked user, got %v", a)
	}
}

func TestCommandWithMessageActions(t *testing.T) {
	f := setupWith(t, func(c *Config) { c.MessageActions = true })
	doc := f.doc(t, f.user, "This title contains a search term", nil)
	a := attachments(f.command(t, slackUserID(f.user), f.slackTeamID(), "contains").Expect(t, http.StatusOK))
	actions, _ := a[0]["actions"].([]any)
	if len(actions) != 1 {
		t.Fatalf("expected one action, got %v", a[0])
	}
	if got := actions[0].(map[string]any); got["name"] != "post" || got["text"] != "Post to Channel" || got["type"] != "button" || got["value"] != doc.Id {
		t.Fatalf("unexpected action %v", got)
	}
}

func TestCommandRejectsWrongToken(t *testing.T) {
	f := setup(t)
	f.post(t, "/api/hooks.slack", map[string]string{
		"token": "wrong-verification-token", "user_id": slackUserID(f.user), "team_id": f.slackTeamID(), "text": "Welcome",
	}).Expect(t, http.StatusUnauthorized)
}

// --- hooks.interactive -----------------------------------------------------

func (f *fixture) interactive(t *testing.T, payload map[string]any) testutil.Response {
	raw, _ := json.Marshal(payload)
	return f.post(t, "/api/hooks.interactive", map[string]string{"payload": string(raw)})
}

func (f *fixture) action(userID, teamID, callbackID string) map[string]any {
	return map[string]any{
		"type": "message_action", "token": verificationToken, "callback_id": callbackID,
		"user": map[string]any{"id": userID}, "team": map[string]any{"id": teamID},
	}
}

func TestInteractivePostsDocument(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "This title contains a search term", nil)
	res := f.interactive(t, f.action(slackUserID(f.user), f.slackTeamID(), doc.Id)).Expect(t, http.StatusOK)
	a := attachments(res)
	if res.JSON["response_type"] != "in_channel" || len(a) != 1 || a[0]["title"] != doc.GetString("title") {
		t.Fatalf("unexpected response %v", res.JSON)
	}
}

func TestInteractiveRefuses(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "This title contains a search term", nil)
	suspended := f.member(t, map[string]any{"suspendedAt": types.NowDateTime()})
	owner := f.member(t, nil)
	private := f.collection(t, "Private", map[string]any{"createdById": owner.Id})
	secret := f.doc(t, owner, "Secret document in a private collection", map[string]any{"outlineCollectionId": private.Id})
	otherTeam := testutil.Team(t, f.app, "Other")
	otherUser := testutil.User(t, f.app, otherTeam, "other@other.test", "member")
	foreign := f.doc(t, otherUser, "Secret document from another team", map[string]any{"outlineCollectionId": ""})

	for name, tc := range map[string]struct {
		user  string
		doc   *core.Record
		block bool
	}{
		"unknown user":       {"unknown-slack-user-id", doc, true},
		"suspended user":     {slackUserID(suspended), doc, true},
		"another team":       {slackUserID(f.user), foreign, false},
		"private collection": {slackUserID(f.user), secret, false},
	} {
		res := f.interactive(t, f.action(tc.user, f.slackTeamID(), tc.doc.Id)).Expect(t, http.StatusOK)
		if res.JSON["response_type"] != "ephemeral" || res.JSON["replace_original"] != false ||
			res.JSON["attachments"] != nil || strings.Contains(res.Body.String(), tc.doc.GetString("title")) {
			t.Fatalf("%s: unexpected response %v", name, res.JSON)
		}
		if blocks, _ := res.JSON["blocks"].([]any); tc.block != (len(blocks) > 0) {
			t.Fatalf("%s: unexpected blocks %v", name, res.JSON)
		}
		if !tc.block && res.JSON["text"] != "You do not have access to this document" {
			t.Fatalf("%s: unexpected text %v", name, res.JSON)
		}
	}
}

func TestInteractiveAndUnfurlSkipTemplates(t *testing.T) {
	f := setup(t)
	f.integration(t, f.user, "command", "command-token", nil)
	tmpl := f.doc(t, f.user, "Meeting template", map[string]any{"template": true})
	res := f.interactive(t, f.action(slackUserID(f.user), f.slackTeamID(), tmpl.Id)).Expect(t, http.StatusOK)
	if res.JSON["text"] != "You do not have access to this document" {
		t.Fatalf("expected a template not to be posted, got %v", res.JSON)
	}
	f.unfurl(t, f.user, baseURL+docURL(tmpl)).Expect(t, http.StatusOK)
	if _, bodies := f.unfurled(t); len(bodies[0]["unfurls"].(map[string]any)) != 0 {
		t.Fatalf("expected a template not to unfurl, got %v", bodies[0])
	}
}

func TestInteractiveValidation(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.user, "Doc", nil)
	f.interactive(t, map[string]any{"type": "message_action", "token": verificationToken, "callback_id": doc.Id}).
		Expect(t, http.StatusBadRequest)
	f.interactive(t, map[string]any{
		"type": "message_action", "token": "wrong-verification-token", "callback_id": "doesnt-matter",
		"user": map[string]any{"id": slackUserID(f.user), "name": "User"},
	}).Expect(t, http.StatusUnauthorized)
	f.post(t, "/api/hooks.interactive", map[string]string{"payload": "not json"}).Expect(t, http.StatusBadRequest)
}

func TestMessageActionsFromEnv(t *testing.T) {
	for value, want := range map[string]bool{"": false, "true": true, "1": true, "false": false, "0": false, "yes": false} {
		t.Setenv("SLACK_MESSAGE_ACTIONS", value)
		if got := ConfigFromEnv().MessageActions; got != want {
			t.Errorf("SLACK_MESSAGE_ACTIONS=%q: got %v, want %v", value, got, want)
		}
	}
}

func TestDecodeAPIResponseStopsAtLimit(t *testing.T) {
	// A body that never ends: decoding must stop at the limit rather than
	// buffer all of it.
	body := io.NopCloser(io.MultiReader(strings.NewReader(`{"ok":true,"x":"`), endless{}))
	err := decodeAPIResponse(&http.Response{Body: body}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want a too-large error", err)
	}
	small := io.NopCloser(strings.NewReader(`{"ok":true}`))
	if err := decodeAPIResponse(&http.Response{Body: small}, nil, nil); err != nil {
		t.Fatalf("small response: %v", err)
	}
}

// endless is a reader of 'a' bytes that never ends.
type endless struct{}

func (endless) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = 'a'
	}
	return len(b), nil
}
