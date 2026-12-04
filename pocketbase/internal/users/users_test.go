package users_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/users"
)

type fixture struct {
	app     core.App
	jobs    *testutil.Jobs
	handler http.Handler
	team    *core.Record
}

// setup registers the endpoint groups as main.go does: the memberships
// tests share documents through documents.add_user.
func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	jobs := &testutil.Jobs{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: jobs}.WithDefaults(app)
	repo.RegisterHooks(app, deps.Events)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	users.Register(app, deps)
	f := &fixture{app: app, jobs: jobs}
	f.team = testutil.Team(t, app, "Acme")
	f.handler = testutil.Handler(t, app)
	return f
}

var emails = 0

// user creates a user of the fixture's team, with extra columns.
func (f *fixture) user(t *testing.T, role string, extra map[string]any) *core.Record {
	t.Helper()
	emails++
	data := map[string]any{
		"name": "User", "email": "user" + string(rune('a'+emails%26)) + strings.Repeat("x", emails/26) + "@example.com",
		"teamId": f.team.Id, "role": role, "lastActiveAt": time.Now(),
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "users", data)
}

func (f *fixture) as(t *testing.T, u *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, u)
}

func (f *fixture) reload(t *testing.T, u *core.Record) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById("users", u.Id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (f *fixture) events(t *testing.T, name, modelID string) int {
	t.Helper()
	n, err := f.app.CountRecords("events", dbx.HashExp{"name": name, "modelId": modelID})
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

// enableEmail turns on SMTP, as EMAIL_ENABLED.
func (f *fixture) enableEmail(t *testing.T) {
	t.Helper()
	s := f.app.Settings()
	s.SMTP.Enabled = true
	s.SMTP.Host = "smtp.example.com"
	if err := f.app.Save(s); err != nil {
		t.Fatal(err)
	}
}

// apiKey gives u an API key and returns a client that uses it.
func (f *fixture) apiKey(t *testing.T, u *core.Record) *testutil.Client {
	t.Helper()
	key := "ol_api_" + security.RandomString(38)
	testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": u.Id, "hash": security.SHA256(key)})
	c := f.as(t, u)
	c.Header.Set("Authorization", "Bearer "+key)
	return c
}

func ids(list []map[string]any) []string {
	out := make([]string, len(list))
	for i, item := range list {
		out[i], _ = item["id"].(string)
	}
	return out
}

func expectIDs(t *testing.T, res testutil.Response, want ...string) {
	t.Helper()
	got := ids(res.List())
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("expected users %v, got %v", want, got)
	}
}

func TestRequireAuthentication(t *testing.T) {
	f := setup(t)
	for _, path := range []string{
		"users.list", "users.info", "users.update", "users.updateEmail", "users.update_role",
		"users.suspend", "users.activate", "users.invite", "users.delete", "userMemberships.list",
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/"+path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: expected 401, got %d", path, rec.Code)
		}
	}
}

// --- users.list (users.test.ts #users.list) --------------------------------

func TestListQuery(t *testing.T) {
	f := setup(t)
	john := f.user(t, "member", map[string]any{"name": "John Doe", "email": "john.doe@example.com"})
	under := f.user(t, "member", map[string]any{"name": "Underscore", "email": "a_b@example.com"})
	f.user(t, "member", map[string]any{"name": "Wildcard", "email": "axb@example.com"})
	c := f.as(t, john)

	// Emails match the query, and LIKE wildcards are literal.
	expectIDs(t, c.Post("/api/users.list", map[string]any{"query": "john.doe@e"}).Expect(t, http.StatusOK), john.Id)
	expectIDs(t, c.Post("/api/users.list", map[string]any{"query": "a_b@example.com"}).Expect(t, http.StatusOK), under.Id)

	// Names match too.
	expectIDs(t, c.Post("/api/users.list", map[string]any{"query": "under"}).Expect(t, http.StatusOK), under.Id)
}

func TestListInvitedBy(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	member := f.user(t, "member", nil)
	invite := f.user(t, "member", map[string]any{"invitedById": admin.Id, "lastActiveAt": nil})

	find := func(res testutil.Response) map[string]any {
		for _, item := range res.List() {
			if item["id"] == invite.Id {
				return item
			}
		}
		t.Fatal("expected the invited user listed")
		return nil
	}
	got := find(f.as(t, admin).Post("/api/users.list", map[string]any{"filter": "all"}).Expect(t, http.StatusOK))
	if by, _ := got["invitedBy"].(map[string]any); by == nil || by["id"] != admin.Id {
		t.Fatalf("expected admins to see the inviting user, got %v", got["invitedBy"])
	}
	got = find(f.as(t, member).Post("/api/users.list", map[string]any{"filter": "all"}).Expect(t, http.StatusOK))
	if _, ok := got["invitedBy"]; ok {
		t.Fatal("expected members not to see the inviting user")
	}
}

func TestListLegacyFilters(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", map[string]any{"name": "Admin"})
	member := f.user(t, "member", map[string]any{"name": "Tester"})
	viewer := f.user(t, "viewer", nil)
	suspended := f.user(t, "member", map[string]any{"suspendedAt": time.Now(), "suspendedById": admin.Id})
	invited := f.user(t, "member", map[string]any{"lastActiveAt": nil})
	c := f.as(t, admin)
	list := func(body map[string]any) testutil.Response {
		return c.Post("/api/users.list", body).Expect(t, http.StatusOK)
	}

	expectIDs(t, list(map[string]any{"query": "test"}), member.Id)
	expectIDs(t, list(map[string]any{"role": "viewer"}), viewer.Id)
	expectIDs(t, list(map[string]any{"filter": "admins"}), admin.Id)
	expectIDs(t, list(map[string]any{"filter": "suspended"}), suspended.Id)
	expectIDs(t, list(map[string]any{"filter": "active"}), admin.Id, member.Id, viewer.Id)
	expectIDs(t, list(map[string]any{"filter": "invited"}), invited.Id)
	expectIDs(t, list(map[string]any{"filter": "all"}), admin.Id, member.Id, viewer.Id, suspended.Id, invited.Id)
	expectIDs(t, list(map[string]any{"ids": []string{member.Id}}), member.Id)
	expectIDs(t, list(map[string]any{"emails": []string{member.GetString("email")}}), member.Id)

	// An explicit role supersedes a role-style status.
	expectIDs(t, list(map[string]any{"role": "viewer", "filter": "admins"}), viewer.Id)

	// Emails are matched in any letter case.
	expectIDs(t, list(map[string]any{"emails": []string{strings.ToUpper(member.GetString("email"))}}), member.Id)

	// Members never see suspended users.
	expectIDs(t, f.as(t, member).Post("/api/users.list", map[string]any{"filter": "suspended"}).Expect(t, http.StatusOK),
		admin.Id, member.Id, viewer.Id, invited.Id)
}

func TestListPagination(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	f.user(t, "member", nil)
	res := f.as(t, admin).Post("/api/users.list", map[string]any{"limit": 1}).Expect(t, http.StatusOK)
	page := res.JSON["pagination"].(map[string]any)
	if len(res.List()) != 1 || page["total"] != float64(2) || page["limit"] != float64(1) {
		t.Fatalf("unexpected page %v", res.JSON["pagination"])
	}
	if len(res.JSON["policies"].([]any)) != 1 {
		t.Fatal("expected a policy for the user")
	}
}

func TestListGuests(t *testing.T) {
	f := setup(t)
	f.user(t, "member", nil)
	guest := f.user(t, "guest", nil)
	f.as(t, guest).Post("/api/users.list", nil).Expect(t, http.StatusForbidden)

	// Postgres refuses the date when the query runs, after authorization.
	far := map[string]any{"field": "createdAt", "operator": "gte", "value": "-P999999999Y"}
	f.as(t, guest).Post("/api/users.list", map[string]any{"filters": []any{far}}).Expect(t, http.StatusForbidden)
	viewer := f.user(t, "viewer", nil)
	f.as(t, viewer).Post("/api/users.list", map[string]any{"filters": []any{
		far, map[string]any{"field": "email", "operator": "eq", "value": "a@example.com"},
	}}).Expect(t, http.StatusForbidden)
	f.as(t, viewer).Post("/api/users.list", map[string]any{"filters": []any{far}}).
		ExpectError(t, http.StatusBadRequest, "Date value in request is out of range")
}

func TestListEmailsAndDetails(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	member := f.user(t, "member", nil)
	viewer := f.user(t, "viewer", nil)
	other := f.user(t, "member", nil)

	listed := func(actor *core.Record) map[string]any {
		for _, item := range f.as(t, actor).Post("/api/users.list", nil).Expect(t, http.StatusOK).List() {
			if item["id"] == other.Id {
				return item
			}
		}
		t.Fatal("expected the other user listed")
		return nil
	}
	if _, ok := listed(viewer)["email"]; ok {
		t.Fatal("expected viewers not to see other users' emails")
	}
	got := listed(member)
	if got["email"] != other.GetString("email") {
		t.Fatal("expected members to see other users' emails")
	}
	if _, ok := got["language"]; ok {
		t.Fatal("expected members not to see other users' details")
	}
	if _, ok := listed(viewer)["preferences"]; ok {
		t.Fatal("expected viewers not to see other users' details")
	}
	got = listed(admin)
	if got["email"] != other.GetString("email") || got["language"] == nil {
		t.Fatalf("expected admins to see other users' details, got %v", got)
	}
}

// --- users.list filters (users.test.ts #users.list filters) ----------------

func TestListFilters(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", map[string]any{"name": "Admin"})
	member := f.user(t, "member", map[string]any{"name": "Filtered Name"})
	viewer := f.user(t, "viewer", nil)
	suspended := f.user(t, "member", map[string]any{"suspendedAt": time.Now(), "suspendedById": admin.Id})
	invited := f.user(t, "member", map[string]any{"lastActiveAt": nil})
	c := f.as(t, admin)
	list := func(filters ...map[string]any) testutil.Response {
		return c.Post("/api/users.list", map[string]any{"filters": filters})
	}
	ok := func(filters ...map[string]any) testutil.Response { return list(filters...).Expect(t, http.StatusOK) }

	expectIDs(t, ok(map[string]any{"field": "role", "operator": "eq", "value": "viewer"}), viewer.Id)
	expectIDs(t, ok(map[string]any{"field": "role", "operator": "in", "value": []string{"viewer", "admin"}}), viewer.Id, admin.Id)
	list(map[string]any{"field": "role", "operator": "eq", "value": "owner"}).Expect(t, http.StatusBadRequest)
	list(map[string]any{"field": "jwtSecret", "operator": "eq", "value": "x"}).Expect(t, http.StatusBadRequest)
	expectIDs(t, ok(map[string]any{"field": "id", "operator": "eq", "value": member.Id}), member.Id)
	expectIDs(t, ok(map[string]any{"field": "email", "operator": "eq", "value": member.GetString("email")}), member.Id)
	expectIDs(t, ok(map[string]any{"field": "name", "operator": "contains", "value": "filtered"}), member.Id)
	expectIDs(t, ok(map[string]any{"field": "lastActiveAt", "operator": "isNull"}), invited.Id)

	// Suspended users only appear when the filter references suspendedAt.
	expectIDs(t, ok(map[string]any{"field": "role", "operator": "eq", "value": "member"}), member.Id, invited.Id)
	expectIDs(t, ok(map[string]any{"field": "suspendedAt", "operator": "isNotNull"}), suspended.Id)
	expectIDs(t, ok(map[string]any{"operator": "OR", "filters": []map[string]any{
		{"field": "suspendedAt", "operator": "isNull"},
		{"field": "suspendedAt", "operator": "isNotNull"},
	}}), admin.Id, member.Id, viewer.Id, suspended.Id, invited.Id)
	expectIDs(t, f.as(t, member).Post("/api/users.list", map[string]any{"filters": []map[string]any{
		{"field": "suspendedAt", "operator": "isNotNull"},
	}}).Expect(t, http.StatusOK))

	// Groups of conditions.
	expectIDs(t, ok(map[string]any{"operator": "OR", "filters": []map[string]any{
		{"field": "role", "operator": "eq", "value": "viewer"},
		{"field": "name", "operator": "eq", "value": "Admin"},
	}}), viewer.Id, admin.Id)

	// Dates.
	expectIDs(t, ok(map[string]any{"field": "createdAt", "operator": "gt", "value": time.Now().Add(time.Hour).Format(time.RFC3339)}))

	// filters cannot be combined with the deprecated parameters, but can
	// with query.
	c.Post("/api/users.list", map[string]any{"filters": []map[string]any{}, "role": "admin"}).Expect(t, http.StatusBadRequest)
	expectIDs(t, c.Post("/api/users.list", map[string]any{
		"query":   "filtered",
		"filters": []map[string]any{{"field": "role", "operator": "eq", "value": "member"}},
	}).Expect(t, http.StatusOK), member.Id)
}

// users.test.ts #users.list with emailDisplay none.
func TestListEmailDisplayNone(t *testing.T) {
	f := setup(t)
	f.team.Set("preferences", map[string]any{"emailDisplay": "none"})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	admin := f.user(t, "admin", nil)
	member := f.user(t, "member", map[string]any{"name": "Member"})
	other := f.user(t, "member", map[string]any{"name": "Searchable", "email": "secret@example.com"})
	c := f.as(t, member)

	expectIDs(t, c.Post("/api/users.list", map[string]any{"query": "secret"}).Expect(t, http.StatusOK))
	expectIDs(t, c.Post("/api/users.list", map[string]any{"query": "searchable"}).Expect(t, http.StatusOK), other.Id)
	expectIDs(t, f.as(t, admin).Post("/api/users.list", map[string]any{"query": "secret"}).Expect(t, http.StatusOK), other.Id)
	c.Post("/api/users.list", map[string]any{"emails": []string{"secret@example.com"}}).Expect(t, http.StatusForbidden)
	c.Post("/api/users.list", map[string]any{"filters": []map[string]any{
		{"field": "email", "operator": "eq", "value": "secret@example.com"},
	}}).Expect(t, http.StatusForbidden)
	c.Post("/api/users.list", map[string]any{"sort": "email"}).Expect(t, http.StatusForbidden)
	expectIDs(t, f.as(t, admin).Post("/api/users.list", map[string]any{"filters": []map[string]any{
		{"field": "email", "operator": "eq", "value": "secret@example.com"},
	}}).Expect(t, http.StatusOK), other.Id)
}

// --- users.info ------------------------------------------------------------

func TestInfo(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	data := f.as(t, user).Post("/api/users.info", nil).Expect(t, http.StatusOK).Data()
	if data["id"] != user.Id || data["email"] != user.GetString("email") || data["language"] != "en_US" {
		t.Fatalf("expected the current user with details, got %v", data)
	}

	other := f.user(t, "member", nil)
	res := f.as(t, other).Post("/api/users.info", map[string]any{"id": user.Id}).Expect(t, http.StatusOK)
	if res.Data()["id"] != user.Id {
		t.Fatal("expected the user")
	}
	if _, ok := res.Data()["preferences"]; ok {
		t.Fatal("expected no details for another member")
	}

	// A user of another workspace is not readable.
	otherTeam := testutil.Team(t, f.app, "Other")
	stranger := testutil.User(t, f.app, otherTeam, "stranger@example.com", "member")
	f.as(t, stranger).Post("/api/users.info", map[string]any{"id": user.Id}).Expect(t, http.StatusForbidden)
}

// --- users.update ----------------------------------------------------------

func TestUpdate(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	user := f.user(t, "member", map[string]any{"avatarUrl": "https://example.com/a.png"})
	c := f.as(t, user)

	data := c.Post("/api/users.update", map[string]any{"name": "New name"}).Expect(t, http.StatusOK).Data()
	if data["name"] != "New name" || f.events(t, "users.update", user.Id) != 1 {
		t.Fatalf("expected the name updated with an event, got %v", data)
	}

	data = f.as(t, admin).Post("/api/users.update", map[string]any{"id": user.Id, "name": "By admin"}).Expect(t, http.StatusOK).Data()
	if data["name"] != "By admin" || data["avatarUrl"] != "https://example.com/a.png" {
		t.Fatalf("expected admins to update others, got %v", data)
	}
	f.as(t, f.user(t, "member", nil)).Post("/api/users.update", map[string]any{"id": user.Id, "name": "x"}).Expect(t, http.StatusForbidden)

	for _, prefs := range []map[string]any{
		{"invalidPreference": "invalidValue"},
		{"rememberLastPath": "invalidValue"},
		{"rememberLastPath": []string{"starred"}},
		{"rememberLastPath": nil},
		{"sidebarSectionOrder": []string{"invalidSection"}},
	} {
		c.Post("/api/users.update", map[string]any{"preferences": prefs}).Expect(t, http.StatusBadRequest)
	}
	data = c.Post("/api/users.update", map[string]any{"preferences": map[string]any{"rememberLastPath": true}}).Expect(t, http.StatusOK).Data()
	if data["preferences"].(map[string]any)["rememberLastPath"] != true {
		t.Fatalf("expected the preference, got %v", data["preferences"])
	}
	data = c.Post("/api/users.update", map[string]any{"preferences": map[string]any{
		"sidebarSectionOrder": []string{"collections", "starred", "shared"},
	}}).Expect(t, http.StatusOK).Data()
	prefs := data["preferences"].(map[string]any)
	if prefs["rememberLastPath"] != true || len(prefs["sidebarSectionOrder"].([]any)) != 3 {
		t.Fatalf("expected the preferences merged, got %v", prefs)
	}

	data = c.Post("/api/users.update", map[string]any{"timezone": "Asia/Calcutta"}).Expect(t, http.StatusOK).Data()
	if data["timezone"] != "Asia/Calcutta" {
		t.Fatalf("expected the timezone, got %v", data["timezone"])
	}
	c.Post("/api/users.update", map[string]any{"timezone": "Mars/Base"}).Expect(t, http.StatusBadRequest)
	c.Post("/api/users.update", map[string]any{"language": "xx_XX"}).Expect(t, http.StatusBadRequest)

	// Clearing the avatar marks it as chosen by the user.
	c.Post("/api/users.update", map[string]any{"avatarUrl": nil}).Expect(t, http.StatusOK)
	if u := f.reload(t, user); u.GetString("avatarUrl") != "" || !strings.Contains(u.GetString("flags"), `"avatarUpdated":0`) {
		t.Fatalf("expected the avatar cleared, got %q %s", u.GetString("avatarUrl"), u.GetString("flags"))
	}
}

func TestNotificationSettings(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	c := f.as(t, user)
	data := c.Post("/api/users.notificationsUnsubscribe", map[string]any{"eventType": "documents.publish"}).Expect(t, http.StatusOK).Data()
	if data["notificationSettings"].(map[string]any)["documents.publish"] != false {
		t.Fatalf("expected the event unsubscribed, got %v", data["notificationSettings"])
	}
	data = c.Post("/api/users.notificationsSubscribe", nil).Expect(t, http.StatusOK).Data()
	settings := data["notificationSettings"].(map[string]any)
	if settings["documents.publish"] != true || len(settings) != 22 {
		t.Fatalf("expected every event subscribed, got %v", settings)
	}
	c.Post("/api/users.notificationsSubscribe", map[string]any{"eventType": "nope"}).Expect(t, http.StatusBadRequest)
}

// --- users.updateEmail -----------------------------------------------------

func TestUpdateEmail(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	taken := f.user(t, "member", nil)
	c := f.as(t, user)

	// Email support is required.
	c.Post("/api/users.updateEmail", map[string]any{"email": "new@example.com"}).Expect(t, http.StatusBadRequest)

	f.enableEmail(t)
	res := c.Post("/api/users.updateEmail", map[string]any{"email": "New@Example.com"}).Expect(t, http.StatusOK)
	if res.JSON["success"] != true || len(f.jobs.Named("EmailTask")) != 1 {
		t.Fatal("expected a verification email")
	}
	job := f.jobs.Named("EmailTask")[0].(map[string]any)
	props := job["props"].(map[string]any)
	if job["templateName"] != "ConfirmUpdateEmail" || props["to"] != "new@example.com" || props["previous"] != user.GetString("email") {
		t.Fatalf("unexpected email %v", job)
	}

	c.Post("/api/users.updateEmail", map[string]any{"email": taken.GetString("email")}).Expect(t, http.StatusBadRequest)
	f.apiKey(t, user).Post("/api/users.updateEmail", map[string]any{"email": "other@example.com"}).Expect(t, http.StatusForbidden)

	// Following the emailed link: a page that follows it again, then the
	// change.
	code := props["code"].(string)
	get := func(token, query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/users.updateEmail?code="+code+query, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}
	session := testutil.Session(t, f.app, user)
	if rec := get(session, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "follow=true") {
		t.Fatalf("expected a client redirect, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := get(session, "&follow=true"); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("expected a redirect to settings, got %d %v", rec.Code, rec.Header())
	}
	if got := f.reload(t, user).GetString("email"); got != "new@example.com" {
		t.Fatalf("expected the email changed, got %s", got)
	}

	// An API key cannot follow the link.
	key := "ol_api_" + security.RandomString(38)
	testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": user.Id, "hash": security.SHA256(key)})
	if rec := get(key, "&follow=true"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for an API key, got %d", rec.Code)
	}
	// Emails outside the allowed domains are refused.
	testutil.Save(t, f.app, "team_domains", map[string]any{"teamId": f.team.Id, "name": "getoutline.com", "createdById": user.Id})
	c.Post("/api/users.updateEmail", map[string]any{"email": "other@example.com"}).Expect(t, http.StatusBadRequest)

	// A bad code goes back home with a notice.
	code = "nope"
	if rec := get(session, "&follow=true"); rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), "expired-token") {
		t.Fatalf("expected the expired notice, got %d %v", rec.Code, rec.Header())
	}
}

// --- users.update_role -----------------------------------------------------

func TestUpdateRole(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	user := f.user(t, "member", nil)
	c := f.as(t, admin)
	role := func(u *core.Record, role string) testutil.Response {
		return c.Post("/api/users.update_role", map[string]any{"id": u.Id, "role": role})
	}

	// Self-hosted teams are on the Community plan, which has no guests.
	role(user, "guest").Expect(t, http.StatusForbidden)
	if f.reload(t, user).GetString("role") != "member" {
		t.Fatal("expected the role unchanged")
	}

	role(user, "admin").Expect(t, http.StatusOK)
	if f.reload(t, user).GetString("role") != "admin" || f.events(t, "users.promote", user.Id) != 1 {
		t.Fatal("expected a promotion")
	}
	role(user, "admin").Expect(t, http.StatusBadRequest)
	role(user, "viewer").Expect(t, http.StatusOK)
	if f.reload(t, user).GetString("role") != "viewer" || f.events(t, "users.demote", user.Id) != 1 {
		t.Fatal("expected a demotion")
	}

	res := role(admin, "member").Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "You cannot change your own role" {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}

	// A user in another team, or none, gets the same error.
	stranger := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "stranger@example.com", "admin")
	role(stranger, "member").Expect(t, http.StatusForbidden)
	role(stranger, "admin").Expect(t, http.StatusForbidden)
	c.Post("/api/users.update_role", map[string]any{"id": "7b2e3c1e-1111-4f5a-9c3d-0123456789ab", "role": "admin"}).Expect(t, http.StatusForbidden)

	f.as(t, f.user(t, "member", nil)).Post("/api/users.update_role", map[string]any{"id": user.Id, "role": "admin"}).Expect(t, http.StatusForbidden)
}

// User.updateMembershipPermissions and checkRoleChange.
func TestRoleChangeHooks(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	user := f.user(t, "member", nil)
	coll := f.as(t, admin).Post("/api/collections.create", map[string]any{"name": "Private"}).Expect(t, http.StatusOK).Data()
	f.as(t, admin).Post("/api/collections.add_user", map[string]any{"id": coll["id"], "userId": user.Id, "permission": "read_write"}).Expect(t, http.StatusOK)

	f.as(t, admin).Post("/api/users.update_role", map[string]any{"id": user.Id, "role": "viewer"}).Expect(t, http.StatusOK)
	m, err := f.app.FindFirstRecordByFilter("user_permissions", "userId = {:u}", dbx.Params{"u": user.Id})
	if err != nil || m.GetString("permission") != "read" {
		t.Fatalf("expected the membership downgraded to read, got %v", m)
	}

	// The last active admin cannot be demoted or suspended, from anywhere.
	admin = f.reload(t, admin)
	admin.Set("role", "member")
	if err := f.app.Save(admin); err == nil || !strings.Contains(err.Error(), "At least one admin is required") {
		t.Fatalf("expected the last admin kept, got %v", err)
	}
}

// --- users.suspend and users.activate --------------------------------------

func TestSuspendAndActivate(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	user := f.user(t, "member", nil)
	c := f.as(t, admin)

	data := c.Post("/api/users.suspend", map[string]any{"id": user.Id}).Expect(t, http.StatusOK).Data()
	if data["isSuspended"] != true || f.reload(t, user).GetString("suspendedById") != admin.Id || f.events(t, "users.suspend", user.Id) != 1 {
		t.Fatalf("expected the user suspended, got %v", data)
	}
	if ev, err := f.app.FindFirstRecordByData("events", "name", "users.suspend"); err != nil || ev.GetString("userId") != user.Id || ev.GetString("actorId") != admin.Id {
		t.Fatalf("expected the event about the user, got %v", ev)
	}
	res := c.Post("/api/users.suspend", map[string]any{"id": admin.Id}).Expect(t, http.StatusForbidden)
	if res.JSON["error"] != "authorization_error" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	f.as(t, f.user(t, "member", nil)).Post("/api/users.suspend", map[string]any{"id": user.Id}).Expect(t, http.StatusForbidden)

	data = c.Post("/api/users.activate", map[string]any{"id": user.Id}).Expect(t, http.StatusOK).Data()
	if data["isSuspended"] != false || f.events(t, "users.activate", user.Id) != 1 {
		t.Fatalf("expected the user active, got %v", data)
	}
	f.as(t, user).Post("/api/users.activate", map[string]any{"id": user.Id}).Expect(t, http.StatusForbidden)
}

// --- users.delete ----------------------------------------------------------

func TestDelete(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	member := f.user(t, "member", nil)

	// The last admin cannot leave while other users remain.
	f.as(t, admin).Post("/api/users.delete", nil).Expect(t, http.StatusBadRequest)

	// A suspended admin does not count.
	f.user(t, "admin", map[string]any{"suspendedAt": time.Now(), "suspendedById": admin.Id})
	res := f.as(t, admin).Post("/api/users.delete", nil).Expect(t, http.StatusBadRequest)
	if !strings.Contains(res.JSON["message"].(string), "Cannot delete account as only admin") {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}

	// With email, deleting one's own account takes the emailed code.
	f.enableEmail(t)
	c := f.as(t, member)
	c.Post("/api/users.requestDelete", nil).Expect(t, http.StatusOK)
	job := f.jobs.Named("EmailTask")[0].(map[string]any)
	code := job["props"].(map[string]any)["deleteConfirmationCode"].(string)
	if job["templateName"] != "ConfirmUserDeleteEmail" || len(code) != 8 {
		t.Fatalf("unexpected email %v", job)
	}
	c.Post("/api/users.delete", map[string]any{"code": "123"}).Expect(t, http.StatusBadRequest)
	c.Post("/api/users.delete", map[string]any{"code": code}).Expect(t, http.StatusOK)
	deleted := f.reload(t, member)
	if deleted.GetDateTime("deletedAt").IsZero() || deleted.GetString("email") != "" || deleted.GetString("name") != "Unknown" ||
		f.events(t, "users.delete", member.Id) != 1 {
		t.Fatalf("expected the user deleted and anonymized, got %v", deleted)
	}

	// Admins delete other users without a code.
	other := f.user(t, "member", nil)
	f.as(t, admin).Post("/api/users.delete", map[string]any{"id": other.Id}).Expect(t, http.StatusOK)
	f.as(t, admin).Post("/api/users.delete", map[string]any{"id": other.Id}).Expect(t, http.StatusNotFound)
}

// --- users.invite and users.resendInvite -----------------------------------

func TestInvite(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	member := f.user(t, "member", nil)
	viewer := f.user(t, "viewer", nil)
	invite := func(c *testutil.Client, invites ...map[string]any) testutil.Response {
		return c.Post("/api/users.invite", map[string]any{"invites": invites})
	}
	one := func(email, role string) map[string]any {
		return map[string]any{"email": email, "name": "Test", "role": role}
	}

	invite(f.as(t, admin), one("guest@example.com", "guest")).Expect(t, http.StatusForbidden)
	f.as(t, admin).Post("/api/users.invite", map[string]any{"invites": "nope"}).Expect(t, http.StatusBadRequest)

	f.enableEmail(t)
	// Names are checked for the users created only, not for existing ones.
	existing := map[string]any{"email": member.GetString("email"), "name": "", "role": "member"}
	data := invite(f.as(t, admin), one("Test@Example.com", "member"), existing).Expect(t, http.StatusOK).Data()
	if len(data["sent"].([]any)) != 1 || len(data["unsent"].([]any)) != 1 || len(data["users"].([]any)) != 1 {
		t.Fatalf("unexpected invites %v", data)
	}
	invited := data["users"].([]any)[0].(map[string]any)
	if invited["email"] != "test@example.com" || invited["role"] != "member" || f.events(t, "users.invite", invited["id"].(string)) != 1 {
		t.Fatalf("unexpected invitee %v", invited)
	}
	job := f.jobs.Named("EmailTask")[0].(map[string]any)
	if job["templateName"] != "InviteEmail" || job["props"].(map[string]any)["to"] != "test@example.com" {
		t.Fatalf("unexpected email %v", job)
	}
	rec := f.reload(t, &core.Record{Id: invited["id"].(string)})
	if rec.GetString("jwtSecret") == "" || rec.GetString("invitedById") != admin.Id {
		t.Fatal("expected a jwtSecret and the inviter")
	}

	// The secret signs the user's tokens, so the event must not log it.
	ev, err := f.app.FindFirstRecordByData("events", "name", "users.invite")
	if err != nil {
		t.Fatal(err)
	}
	if changes := ev.GetString("changes"); strings.Contains(changes, "jwtSecret") || strings.Contains(changes, rec.GetString("jwtSecret")) {
		t.Fatalf("expected the jwtSecret left out of the event, got %s", changes)
	}

	// Roles: only admins invite admins, viewers only invite viewers.
	data = invite(f.as(t, admin), one("admin2@example.com", "admin"), one("viewer2@example.com", "viewer")).Expect(t, http.StatusOK).Data()
	if users := data["users"].([]any); users[0].(map[string]any)["role"] != "admin" || users[1].(map[string]any)["role"] != "viewer" {
		t.Fatalf("unexpected roles %v", users)
	}

	// Members invite only when the team lets them; viewers never.
	invite(f.as(t, member), one("m@example.com", "member")).Expect(t, http.StatusForbidden)
	f.team.Set("preferences", map[string]any{"membersCanInvite": true})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	data = invite(f.as(t, member), one("m@example.com", "admin")).Expect(t, http.StatusOK).Data()
	if data["users"].([]any)[0].(map[string]any)["role"] != "member" {
		t.Fatal("expected members to invite members only")
	}
	invite(f.as(t, viewer), one("v@example.com", "member")).Expect(t, http.StatusForbidden)

	// Emails the inviter may not read are left out.
	f.team.Set("preferences", map[string]any{"membersCanInvite": true, "emailDisplay": "none"})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	data = invite(f.as(t, member), one("hidden@example.com", "member")).Expect(t, http.StatusOK).Data()
	if _, ok := data["users"].([]any)[0].(map[string]any)["email"]; ok {
		t.Fatal("expected the email left out")
	}

	many := make([]map[string]any, 21)
	for i := range many {
		many[i] = one("u"+strings.Repeat("x", i)+"@example.com", "member")
	}
	invite(f.as(t, admin), many...).Expect(t, http.StatusBadRequest)
	invite(f.as(t, admin), map[string]any{"email": "noname@example.com", "name": "", "role": "member"}).Expect(t, http.StatusBadRequest)

	// Members are held to the allowed domains.
	testutil.Save(t, f.app, "team_domains", map[string]any{"teamId": f.team.Id, "name": "acme.com", "createdById": admin.Id})
	if res := invite(f.as(t, member), one("x@example.com", "member")).Expect(t, http.StatusForbidden); res.JSON["error"] != "domain_not_allowed" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
}

func TestResendInvite(t *testing.T) {
	f := setup(t)
	admin := f.user(t, "admin", nil)
	invited := f.user(t, "member", map[string]any{"lastActiveAt": nil, "flags": map[string]int{"inviteSent": 1}})
	f.enableEmail(t)
	c := f.as(t, admin)
	c.Post("/api/users.resendInvite", map[string]any{"id": invited.Id}).Expect(t, http.StatusOK)
	c.Post("/api/users.resendInvite", map[string]any{"id": invited.Id}).Expect(t, http.StatusOK)
	c.Post("/api/users.resendInvite", map[string]any{"id": invited.Id}).Expect(t, http.StatusBadRequest)
	if n := len(f.jobs.Named("EmailTask")); n != 2 {
		t.Fatalf("expected two emails, got %d", n)
	}
	c.Post("/api/users.resendInvite", map[string]any{"id": admin.Id}).Expect(t, http.StatusForbidden)
}

// User.deletePreviousAvatar
func TestReplacedAvatarIsDeleted(t *testing.T) {
	f := setup(t)
	ada := f.user(t, "member", nil)
	bob := f.user(t, "member", nil)
	attachment := func(owner *core.Record) *core.Record {
		return testutil.Save(t, f.app, "attachments", map[string]any{
			"teamId": f.team.Id, "userId": owner.Id, "key": "uploads/" + owner.Id + "/a/avatar.png", "contentType": "image/png", "size": 1, "acl": "public-read",
		})
	}
	own, others := attachment(ada), attachment(bob)

	// Each update loads ada again, as requests do, so Original holds the
	// stored avatar.
	set := func(field string, value any) {
		t.Helper()
		fresh, err := f.app.FindRecordById("users", ada.Id)
		if err != nil {
			t.Fatal(err)
		}
		testutil.Set(t, f.app, fresh, field, value)
	}

	set("avatarUrl", files.RedirectURL(own.Id))
	set("name", "Ada")
	set("avatarUrl", "https://example.com/ada.png")
	jobs := f.jobs.Named(files.DeleteAttachmentTask)
	if len(jobs) != 1 || jobs[0].(files.DeleteAttachmentProps).AttachmentID != own.Id {
		t.Fatalf("expected the replaced avatar to be deleted, got %v", jobs)
	}

	// Not an attachment of someone else.
	set("avatarUrl", files.RedirectURL(others.Id))
	set("avatarUrl", "")
	if n := len(f.jobs.Named(files.DeleteAttachmentTask)); n != 1 {
		t.Fatalf("%d attachment deletions", n)
	}

	// Not the same attachment under another URL, nor an image of a
	// document.
	same := attachment(ada)
	set("avatarUrl", files.RedirectURL(same.Id))
	set("avatarUrl", "https://docs.example.com"+files.RedirectURL(strings.ToUpper(same.Id)))
	if n := len(f.jobs.Named(files.DeleteAttachmentTask)); n != 1 {
		t.Fatalf("%d attachment deletions after a new URL for the same avatar", n)
	}
	doc := testutil.Document(t, f.app, nil, ada, "Doc", nil)
	image := testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": f.team.Id, "userId": ada.Id, "documentId": doc.Id, "key": "uploads/" + ada.Id + "/b/image.png", "contentType": "image/png", "size": 1, "acl": "private",
	})
	set("avatarUrl", files.RedirectURL(image.Id))
	set("avatarUrl", "")
	jobs = f.jobs.Named(files.DeleteAttachmentTask)
	if len(jobs) != 2 || jobs[1].(files.DeleteAttachmentProps).AttachmentID != same.Id {
		t.Fatalf("expected only the replaced avatar to be deleted, got %v", jobs)
	}

	// Unlike Node, deleting the account deletes its avatar too.
	last := attachment(ada)
	set("avatarUrl", files.RedirectURL(last.Id))
	admin := f.user(t, "admin", nil)
	f.as(t, admin).Post("/api/users.delete", map[string]any{"id": ada.Id}).Expect(t, http.StatusOK)
	jobs = f.jobs.Named(files.DeleteAttachmentTask)
	if len(jobs) != 3 || jobs[2].(files.DeleteAttachmentProps).AttachmentID != last.Id {
		t.Fatalf("expected the deleted user's avatar to be deleted, got %v", jobs)
	}
}
