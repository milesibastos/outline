package oauth_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/checks"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests mirror server/routes/api/oauthClients/oauthClients.test.ts,
// server/routes/api/oauthAuthentications/oauthAuthentications.test.ts and
// the OAuthClient model tests.

const secretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type published struct {
	mu     sync.Mutex
	events []events.Event
}

func (p *published) Publish(_ core.App, e events.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, e)
	return nil
}

func (p *published) count(name string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, e := range p.events {
		if e.Name == name {
			n++
		}
	}
	return n
}

type fixture struct {
	app          core.App
	handler      http.Handler
	published    *published
	jobs         *testutil.Jobs
	team, other  *core.Record
	admin, user  *core.Record
	outsider     *core.Record
	otherCreator *core.Record
}

func setup(t *testing.T) *fixture {
	return setupWith(t, auth.Config{}, oauth.Config{})
}

// setupWith is setup with the sign-in and OAuth settings.
func setupWith(t *testing.T, authCfg auth.Config, cfg oauth.Config) *fixture {
	t.Helper()
	app := testutil.App(t)
	checks.Register(app)
	f := &fixture{app: app, published: &published{}, jobs: &testutil.Jobs{}}
	stub := &content.Stub{}
	authCfg.SecretKey = secretKey
	deps := service.Deps{Auth: authCfg, SecretKey: secretKey, Content: stub, Collab: stub, Jobs: f.jobs, Events: f.published}
	events.Register(app, deps.Events, oauth.Audited...)
	oauth.Register(app, deps, cfg, nil)
	f.team = testutil.Team(t, app, "Acme")
	f.other = testutil.Team(t, app, "Other")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.user = testutil.User(t, app, f.team, "user@acme.test", "member")
	f.outsider = testutil.User(t, app, f.other, "user@other.test", "member")
	f.otherCreator = testutil.User(t, app, f.other, "admin@other.test", "admin")
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

// anonymous calls the API without credentials.
func (f *fixture) anonymous(t *testing.T) *testutil.Client {
	c := testutil.NewClient(t, f.app, f.handler, f.user)
	c.Header.Set("Authorization", "")
	return c
}

// withAPIKey calls the API as user with an API key of the scope.
func (f *fixture) withAPIKey(t *testing.T, user *core.Record, scope ...string) *testutil.Client {
	key := "ol_api_" + security.RandomString(38)
	testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": user.Id, "hash": security.SHA256(key), "scope": scope})
	c := f.as(t, user)
	c.Header.Set("Authorization", "Bearer "+key)
	return c
}

type clientOpts struct {
	team, creator *core.Record
	name          string
	published     bool
	clientID      string
	redirectURIs  []string
}

// client creates an OAuth client as OAuthClient.create does.
func (f *fixture) client(t *testing.T, o clientOpts) oauth.Client {
	t.Helper()
	data := map[string]any{"name": o.name, "published": o.published, "clientType": "confidential"}
	if data["name"] == "" {
		data["name"] = "Test Client"
	}
	if o.team != nil {
		data["teamId"] = o.team.Id
	}
	if o.creator != nil {
		data["createdById"] = o.creator.Id
	}
	if o.clientID != "" {
		data["clientId"] = o.clientID
		data["clientType"] = "public"
	}
	data["redirectUris"] = o.redirectURIs
	if o.redirectURIs == nil {
		data["redirectUris"] = []string{"https://example.com/callback"}
	}
	c, _, err := oauth.NewClient(f.app, secretKey, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app.Save(c.Record); err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fixture) secret(t *testing.T, c oauth.Client) string {
	t.Helper()
	fresh, err := oauth.FindClient(f.app, c.Id)
	if err != nil || fresh == nil {
		t.Fatalf("client %s: %v", c.Id, err)
	}
	s, err := fresh.Secret(secretKey)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// authentication creates a grant as buildOAuthAuthentication does.
func (f *fixture) authentication(t *testing.T, client oauth.Client, user *core.Record, scope ...string) *core.Record {
	return testutil.Save(t, f.app, oauth.AuthenticationsCollection, map[string]any{
		"oauthClientId":         client.Id,
		"userId":                user.Id,
		"scope":                 scope,
		"accessTokenHash":       security.SHA256(security.RandomString(20)),
		"refreshTokenHash":      security.SHA256(security.RandomString(20)),
		"accessTokenExpiresAt":  types.NowDateTime().Add(time.Hour),
		"refreshTokenExpiresAt": types.NowDateTime().Add(24 * time.Hour),
	})
}

func expectUnauthenticated(t *testing.T, res testutil.Response) {
	t.Helper()
	res.Expect(t, http.StatusUnauthorized)
	if res.JSON["error"] != "authentication_required" || res.JSON["message"] != "Authentication required" || res.JSON["ok"] != false {
		t.Fatalf("unexpected body %v", res.JSON)
	}
}

func TestRequireAuthentication(t *testing.T) {
	f := setup(t)
	for _, path := range []string{
		"oauthClients.list", "oauthClients.info", "oauthClients.create", "oauthClients.update",
		"oauthClients.rotate_secret", "oauthClients.delete", "oauthAuthentications.list", "oauthAuthentications.delete",
	} {
		expectUnauthenticated(t, f.anonymous(t).Post("/api/"+path, nil))
	}
}

func TestListClients(t *testing.T) {
	f := setup(t)
	f.client(t, clientOpts{team: f.other, creator: f.otherCreator, name: "Another Client", published: true})
	f.client(t, clientOpts{team: f.team, creator: f.admin, name: "Published Client", published: true})
	f.client(t, clientOpts{team: f.team, creator: f.admin, name: "Unpublished Client"})
	// Clients no user created serve MCP and are not listed.
	f.client(t, clientOpts{team: f.team, name: "Registered"})
	cimd := f.client(t, clientOpts{clientID: "https://mcp.example.com/client.json", name: "Metadata"})

	res := f.as(t, f.admin).Post("/api/oauthClients.list", nil).Expect(t, http.StatusOK)
	list := res.List()
	var names []string
	for _, c := range list {
		names = append(names, c["name"].(string))
		if c["clientId"] == cimd.ClientID() {
			t.Fatal("metadata document client listed")
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Published Client", "Unpublished Client"}) {
		t.Fatalf("unexpected clients %v", names)
	}
	if list[0]["id"] == nil || list[0]["redirectUris"] == nil || list[0]["clientSecret"] == nil {
		t.Fatalf("expected the managed shape, got %v", list[0])
	}
	if res.JSON["pagination"].(map[string]any)["total"] != float64(2) || len(res.JSON["policies"].([]any)) != 2 {
		t.Fatalf("unexpected pagination or policies %v", res.JSON)
	}

	// Only admins list clients.
	f.as(t, f.user).Post("/api/oauthClients.list", nil).Expect(t, http.StatusForbidden)
}

func TestClientInfo(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.admin})

	// An admin gets the confidential shape, with the secret.
	data := f.as(t, f.admin).Post("/api/oauthClients.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
	if data["id"] != c.Id || data["name"] != "Test Client" || data["published"] != false ||
		data["clientSecret"] != f.secret(t, c) || !strings.HasPrefix(data["clientSecret"].(string), oauth.ClientSecretPrefix) {
		t.Fatalf("unexpected admin view %v", data)
	}
	if uris := data["redirectUris"].([]any); len(uris) != 1 || uris[0] != "https://example.com/callback" {
		t.Fatalf("unexpected redirectUris %v", uris)
	}

	// A read-only credential does not get the secret, a write one does.
	data = f.withAPIKey(t, f.admin, "read").Post("/api/oauthClients.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
	if data["name"] != "Test Client" || data["clientSecret"] != nil {
		t.Fatalf("read-only key got %v", data)
	}
	data = f.withAPIKey(t, f.admin, "write").Post("/api/oauthClients.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
	if data["clientSecret"] != f.secret(t, c) {
		t.Fatalf("write key got %v", data)
	}

	// A member gets the published shape.
	data = f.as(t, f.user).Post("/api/oauthClients.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
	if data["id"] != nil || data["name"] != "Test Client" || data["clientSecret"] != nil {
		t.Fatalf("member got %v", data)
	}

	// Another workspace cannot read an unpublished client.
	f.as(t, f.outsider).Post("/api/oauthClients.info", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	f.as(t, f.user).Post("/api/oauthClients.info", map[string]any{}).Expect(t, http.StatusBadRequest)
	f.as(t, f.user).Post("/api/oauthClients.info", map[string]any{"clientId": "missing"}).Expect(t, http.StatusNotFound)
}

func TestPublishedClientInfo(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.admin, published: true,
		redirectURIs: []string{"https://example.com/callback", "https://another.com/callback"}})

	for _, body := range []map[string]any{{"id": c.Id}, {"clientId": c.ClientID()}} {
		res := f.as(t, f.outsider).Post("/api/oauthClients.info", body).Expect(t, http.StatusOK)
		data := res.Data()
		if data["name"] != "Test Client" || data["published"] != true || data["id"] != nil || data["redirectUris"] != nil {
			t.Fatalf("unexpected published view %v", data)
		}
		if len(res.JSON["policies"].([]any)) != 0 {
			t.Fatalf("expected no policies for another workspace's client, got %v", res.JSON["policies"])
		}
	}

	// redirectUri must be one of the client's.
	f.as(t, f.outsider).Post("/api/oauthClients.info", map[string]any{
		"clientId": c.ClientID(), "redirectUri": "https://example.com/callback",
	}).Expect(t, http.StatusOK)
	res := f.as(t, f.outsider).Post("/api/oauthClients.info", map[string]any{
		"clientId": c.ClientID(), "redirectUri": "https://malicious.com/callback",
	}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "redirect_uri is invalid" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
}

func TestCreateClient(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.admin).Post("/api/oauthClients.create", map[string]any{
		"name": "Test Client", "redirectUris": []string{"https://example.com/callback"},
	}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["id"] == nil || data["name"] != "Test Client" || data["clientType"] != "confidential" || data["published"] != false {
		t.Fatalf("unexpected client %v", data)
	}
	if uris := data["redirectUris"].([]any); len(uris) != 1 || uris[0] != "https://example.com/callback" {
		t.Fatalf("unexpected redirectUris %v", uris)
	}
	stored, _ := oauth.FindClient(f.app, data["id"].(string))
	if stored.GetString("teamId") != f.team.Id || stored.GetString("createdById") != f.admin.Id ||
		len(stored.ClientID()) != 20 || data["clientSecret"] != f.secret(t, *stored) {
		t.Fatalf("unexpected stored client %v", stored.PublicExport())
	}
	// The secret is stored encrypted, and never in the audit event.
	if strings.Contains(stored.GetString("clientSecret"), oauth.ClientSecretPrefix) {
		t.Fatal("client secret stored in plain text")
	}
	if f.published.count("oauthClients.create") != 1 {
		t.Fatalf("expected an oauthClients.create event, got %+v", f.published.events)
	}
	for _, e := range f.published.events {
		if e.Changes != nil && e.Changes.Attributes["clientSecret"] != nil {
			t.Fatal("client secret in the event changeset")
		}
	}

	res = f.as(t, f.admin).Post("/api/oauthClients.create", map[string]any{
		"name": "Test Client", "redirectUris": []string{"https://example.com/callback", "https://example.com/callback"},
	}).Expect(t, http.StatusBadRequest)
	if !strings.Contains(res.JSON["message"].(string), "Must not contain duplicate urls") {
		t.Fatalf("unexpected error %v", res.JSON)
	}

	for body, message := range map[string]map[string]any{
		"redirectUris: At least one redirect uri is required": {"name": "x", "redirectUris": []string{}},
		"0: Invalid URL":                {"name": "x", "redirectUris": []string{"not a url"}},
		"Must not contain a URL (name)": {"name": "Visit https://evil.com", "redirectUris": []string{"https://example.com/cb"}},
	} {
		res := f.as(t, f.admin).Post("/api/oauthClients.create", message).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != body {
			t.Fatalf("expected %q, got %v", body, res.JSON["message"])
		}
	}
	f.as(t, f.user).Post("/api/oauthClients.create", map[string]any{
		"name": "Member", "redirectUris": []string{"https://example.com/callback"},
	}).Expect(t, http.StatusForbidden)
}

func TestUpdateClient(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.admin, published: true})
	data := f.as(t, f.admin).Post("/api/oauthClients.update", map[string]any{
		"id": c.Id, "published": false, "name": "Renamed", "description": nil,
	}).Expect(t, http.StatusOK).Data()
	if data["name"] != "Renamed" || data["published"] != false || data["clientSecret"] != f.secret(t, c) {
		t.Fatalf("unexpected client %v", data)
	}
	var update *events.Event
	for i, e := range f.published.events {
		if e.Name == "oauthClients.update" {
			update = &f.published.events[i]
		}
	}
	if update == nil || update.Data["name"] != "Renamed" || update.Changes.Previous["published"] != true {
		t.Fatalf("unexpected update event %+v", update)
	}

	// Another workspace's admin, and clients no user created, cannot change.
	f.as(t, f.otherCreator).Post("/api/oauthClients.update", map[string]any{"id": c.Id, "name": "x"}).Expect(t, http.StatusForbidden)
	dcr := f.client(t, clientOpts{team: f.team})
	f.as(t, f.admin).Post("/api/oauthClients.update", map[string]any{"id": dcr.Id, "name": "x"}).Expect(t, http.StatusForbidden)

	// An update that changes nothing records no event, and null is refused
	// for fields the schema only makes optional.
	before := f.published.count("oauthClients.update")
	f.as(t, f.admin).Post("/api/oauthClients.update", map[string]any{"id": c.Id, "name": "Renamed"}).Expect(t, http.StatusOK)
	if f.published.count("oauthClients.update") != before {
		t.Fatal("an unchanged update recorded an event")
	}
	for _, key := range []string{"clientType", "name", "redirectUris", "published"} {
		f.as(t, f.admin).Post("/api/oauthClients.update", map[string]any{"id": c.Id, key: nil}).Expect(t, http.StatusBadRequest)
	}
}

func TestRotateSecret(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.admin})
	original := f.secret(t, c)
	data := f.as(t, f.admin).Post("/api/oauthClients.rotate_secret", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
	if data["id"] != c.Id || data["clientSecret"] == nil || data["clientSecret"] == original || data["clientSecret"] != f.secret(t, c) {
		t.Fatalf("unexpected rotation %v (was %s)", data, original)
	}
}

// A secret the Node server stored reads the same: the @Encrypted decorator
// encrypts JSON.stringify(value).
func TestNodeClientSecret(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.admin})
	// '"ol_sk_secret"' encrypted with secretKey and an IV of 16 bytes of 7.
	c.Set("clientSecret", "BwcHBwcHBwcHBwcHBwcHB2mdxXFMUgd/PtnFhQ60JT4=")
	if err := f.app.Save(c.Record); err != nil {
		t.Fatal(err)
	}
	if got := f.secret(t, c); got != "ol_sk_secret" {
		t.Fatalf("secret = %q", got)
	}
}

func TestDeleteClient(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.admin})
	res := f.as(t, f.admin).Post("/api/oauthClients.delete", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
	if res.JSON["success"] != true {
		t.Fatalf("unexpected body %v", res.JSON)
	}
	if found, _ := oauth.FindClient(f.app, c.Id); found != nil {
		t.Fatal("client not deleted")
	}
	if f.published.count("oauthClients.delete") != 1 {
		t.Fatalf("expected an oauthClients.delete event, got %v", f.published.events)
	}
	f.as(t, f.admin).Post("/api/oauthClients.delete", map[string]any{"id": c.Id}).Expect(t, http.StatusNotFound)
}

func TestListAuthentications(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.user})
	f.authentication(t, c, f.user, "read")
	// A second grant with the same scope is listed once.
	f.authentication(t, c, f.user, "read")
	f.authentication(t, c, f.admin, "read")

	res := f.as(t, f.user).Post("/api/oauthAuthentications.list", nil).Expect(t, http.StatusOK)
	list := res.List()
	if len(list) != 1 || list[0]["id"] == nil || list[0]["oauthClient"].(map[string]any)["name"] != "Test Client" {
		t.Fatalf("unexpected list %v", list)
	}
	if res.JSON["policies"] == nil {
		t.Fatal("expected policies")
	}

	other := testutil.User(t, f.app, f.team, "another@acme.test", "member")
	if list := f.as(t, other).Post("/api/oauthAuthentications.list", nil).Expect(t, http.StatusOK).List(); len(list) != 0 {
		t.Fatalf("expected no grants, got %v", list)
	}
}

func liveGrants(t *testing.T, app core.App, user *core.Record, client oauth.Client) []*core.Record {
	t.Helper()
	records, err := app.FindAllRecords(oauth.AuthenticationsCollection,
		dbx.HashExp{"userId": user.Id, "oauthClientId": client.Id, "deletedAt": ""})
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func TestDeleteAuthentications(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.user})
	f.as(t, f.user).Post("/api/oauthAuthentications.delete", map[string]any{"oauthClientId": ""}).Expect(t, http.StatusBadRequest)

	// With a scope, only the grants of exactly that scope go.
	f.authentication(t, c, f.user, "read")
	f.authentication(t, c, f.user, "write")
	f.as(t, f.user).Post("/api/oauthAuthentications.delete", map[string]any{
		"oauthClientId": c.Id, "scope": []string{"read"},
	}).Expect(t, http.StatusOK)
	grants := liveGrants(t, f.app, f.user, c)
	if len(grants) != 1 || !strings.Contains(grants[0].GetString("scope"), "write") {
		t.Fatalf("unexpected grants %v", grants)
	}

	// Without one, every grant to the client goes, each audited.
	f.authentication(t, c, f.user, "read")
	res := f.as(t, f.user).Post("/api/oauthAuthentications.delete", map[string]any{"oauthClientId": c.Id}).Expect(t, http.StatusOK)
	if res.JSON["success"] != true || len(liveGrants(t, f.app, f.user, c)) != 0 {
		t.Fatalf("grants left: %v", liveGrants(t, f.app, f.user, c))
	}
	if n := f.published.count("oauthAuthentications.delete"); n != 3 {
		t.Fatalf("expected 3 delete events, got %d", n)
	}

	// Others' grants stay, and a scope must be a list.
	f.authentication(t, c, f.admin, "read")
	f.as(t, f.user).Post("/api/oauthAuthentications.delete", map[string]any{"oauthClientId": c.Id, "scope": "read"}).Expect(t, http.StatusBadRequest)
	f.as(t, f.user).Post("/api/oauthAuthentications.delete", map[string]any{"oauthClientId": c.Id}).Expect(t, http.StatusOK)
	if len(liveGrants(t, f.app, f.admin, c)) != 1 {
		t.Fatal("another user's grant was deleted")
	}

	// An API key cannot revoke grants.
	f.withAPIKey(t, f.user, "write").Post("/api/oauthAuthentications.delete", map[string]any{"oauthClientId": c.Id}).Expect(t, http.StatusForbidden)

	// A null scope is refused, not taken as every scope.
	f.authentication(t, c, f.user, "read")
	f.as(t, f.user).Post("/api/oauthAuthentications.delete", map[string]any{"oauthClientId": c.Id, "scope": nil}).Expect(t, http.StatusBadRequest)
	if len(liveGrants(t, f.app, f.user, c)) != 1 {
		t.Fatal("a null scope revoked grants")
	}
}

// Like Sequelize, saves validate only the fields they change, so a grant or
// client stored before a validator existed can still be revoked or deleted.
func TestLegacyRecordsStayDeletable(t *testing.T) {
	f := setup(t)
	c := f.client(t, clientOpts{team: f.team, creator: f.user})
	legacy := f.authentication(t, c, f.user, "read")
	legacy.Set("scope", []string{"documents:read,documents:write"})
	if err := f.app.SaveNoValidate(legacy); err != nil {
		t.Fatal(err)
	}
	f.as(t, f.user).Post("/api/oauthAuthentications.delete", map[string]any{"oauthClientId": c.Id}).Expect(t, http.StatusOK)
	if len(liveGrants(t, f.app, f.user, c)) != 0 {
		t.Fatal("the grant with a legacy scope was not revoked")
	}

	named := f.client(t, clientOpts{team: f.team, creator: f.admin})
	named.Set("name", "Visit https://example.com")
	if err := f.app.SaveNoValidate(named.Record); err != nil {
		t.Fatal(err)
	}
	f.as(t, f.admin).Post("/api/oauthClients.update", map[string]any{"id": named.Id, "published": true}).Expect(t, http.StatusOK)
	f.as(t, f.admin).Post("/api/oauthClients.delete", map[string]any{"id": named.Id}).Expect(t, http.StatusOK)

	// A change to the field is still validated.
	other := f.client(t, clientOpts{team: f.team, creator: f.admin})
	f.as(t, f.admin).Post("/api/oauthClients.update", map[string]any{"id": other.Id, "name": "Visit https://example.com"}).Expect(t, http.StatusBadRequest)
}

func TestModel(t *testing.T) {
	f := setup(t)
	dcr := f.client(t, clientOpts{team: f.team})
	user := f.client(t, clientOpts{team: f.team, creator: f.admin})
	cimd := f.client(t, clientOpts{clientID: "https://mcp.example.com/client.json"})
	if !dcr.IsDCR() || dcr.IsCIMD() || !dcr.IsMCP() {
		t.Fatal("expected a dynamically registered client")
	}
	if user.IsDCR() || user.IsCIMD() || user.IsMCP() {
		t.Fatal("expected a user created client")
	}
	if cimd.IsDCR() || !cimd.IsCIMD() || !cimd.IsMCP() || cimd.GetString("clientSecret") != "" {
		t.Fatal("expected a metadata document client without a secret")
	}
	if dcr.GetString("registrationAccessTokenHash") == "" || user.GetString("registrationAccessTokenHash") != "" {
		t.Fatal("only dynamically registered clients get a registration token")
	}

	// MCP clients may have a URL in their name, others not.
	f.client(t, clientOpts{team: f.team, name: "Client https://mcp.example.com"})
	f.client(t, clientOpts{clientID: "https://mcp.example.com/other.json", name: "Client https://mcp.example.com"})
	c, _, _ := oauth.NewClient(f.app, secretKey, map[string]any{
		"name": "Client https://example.com", "teamId": f.team.Id, "createdById": f.admin.Id,
		"clientType": "public", "redirectUris": []string{"https://example.com/cb"},
	})
	if err := f.app.Save(c.Record); err == nil || !strings.Contains(err.Error(), "Must not contain a URL") {
		t.Fatalf("expected a URL in the name to be refused, got %v", err)
	}

	// A workspace client must not be a metadata document, and the reverse.
	for _, data := range []map[string]any{
		{"clientId": "https://example.com/c.json", "teamId": f.team.Id},
		{"createdById": f.admin.Id},
	} {
		data["name"] = "x"
		data["clientType"] = "public"
		data["redirectUris"] = []string{"https://example.com/cb"}
		c, _, _ := oauth.NewClient(f.app, secretKey, data)
		if err := f.app.Save(c.Record); err == nil {
			t.Fatalf("expected %v to be refused", data)
		}
	}
}

func TestProcessors(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	other := testutil.Team(t, app, "Other")
	admin := testutil.User(t, app, team, "admin@acme.test", "admin")
	outsider := testutil.User(t, app, other, "user@other.test", "member")
	queue := newQueue(t, app)
	f := &fixture{app: app}
	c := f.client(t, clientOpts{team: team, creator: admin, published: true})
	inside := f.authentication(t, c, admin, "read")
	outside := f.authentication(t, c, outsider, "read")

	// Unpublishing revokes the grants of other workspaces' users.
	publish(t, app, queue, events.Event{Name: "oauthClients.update", ModelID: c.Id,
		Changes: &events.Changes{Previous: map[string]any{"published": true}, Attributes: map[string]any{"published": false}}})
	if live(t, app, inside) != true || live(t, app, outside) != false {
		t.Fatal("expected only the outside grant to be revoked")
	}

	// Deleting revokes them all.
	publish(t, app, queue, events.Event{Name: "oauthClients.delete", ModelID: c.Id})
	if live(t, app, inside) {
		t.Fatal("expected every grant to be revoked")
	}
}

func live(t *testing.T, app core.App, r *core.Record) bool {
	t.Helper()
	fresh, err := app.FindRecordById(r.Collection(), r.Id)
	if err != nil {
		t.Fatal(err)
	}
	return fresh.GetDateTime("deletedAt").IsZero()
}

func newQueue(t *testing.T, app core.App) *jobs.Queue {
	t.Helper()
	q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond})
	oauth.RegisterProcessors(q)
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Stop)
	return q
}

// publish queues the event for the processors and waits for them to run.
func publish(t *testing.T, app core.App, q *jobs.Queue, ev events.Event) {
	t.Helper()
	if err := q.Publish(app, ev); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if n, _ := app.CountRecords(jobs.Collection); n == 0 {
			return
		}
	}
	t.Fatal("the processors did not finish")
}
