package teams_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ported from server/routes/api/teams/teams.test.ts.

func TestTeamsCreate(t *testing.T) {
	f := setup(t, true)
	admin := f.as(t, f.admin)

	// creates a team
	res := admin.Post("/api/teams.create", map[string]any{"name": "Initech"}).Expect(t, http.StatusOK)
	team := res.Data()["team"].(map[string]any)
	if team["name"] != "Initech" || team["subdomain"] != "initech" || team["url"] != "https://initech.outline.test" {
		t.Fatalf("unexpected team %v", team)
	}
	if _, ok := team["allowedDomains"]; ok {
		t.Fatal("a new team is presented without its domains")
	}
	id := team["id"].(string)
	if f.count(t, "events", dbx.HashExp{"name": "teams.create", "teamId": id}) != 1 ||
		f.count(t, "events", dbx.HashExp{"name": "users.create", "teamId": id}) != 1 {
		t.Fatal("expected teams.create and users.create events")
	}
	// The new workspace has the current one's sign-in providers and the
	// person as its admin, linked to the same account.
	providers, _ := f.app.FindAllRecords("authentication_providers", dbx.HashExp{"teamId": id})
	if len(providers) != 1 || providers[0].GetString("providerId") != f.slack.GetString("providerId") {
		t.Fatalf("expected the slack provider to be copied, got %v", providers)
	}
	user, err := f.app.FindFirstRecordByFilter("users", "teamId = {:id}", dbx.Params{"id": id})
	if err != nil || user.GetString("role") != "admin" || user.GetString("accountId") != f.find(t, "users", f.admin.Id).GetString("accountId") {
		t.Fatalf("unexpected admin %v %v", user, err)
	}

	// The transfer URL signs the person in to the new workspace, once.
	transfer, _ := url.Parse(res.Data()["transferUrl"].(string))
	if transfer.Host != "initech.outline.test" || transfer.Path != "/auth/redirect" {
		t.Fatalf("unexpected transfer url %v", transfer)
	}
	redirect := httptest.NewRecorder()
	f.handler.ServeHTTP(redirect, httptest.NewRequest(http.MethodGet, transfer.RequestURI(), nil))
	if redirect.Code != http.StatusFound || !strings.Contains(strings.Join(redirect.Header().Values("Set-Cookie"), ";"), "accessToken=") {
		t.Fatalf("expected a session, got %d %v", redirect.Code, redirect.Header())
	}

	// strips a top-level domain from the generated subdomain, also when
	// preceded by whitespace
	for name, want := range map[string]string{"globex.com": "globex", "umbrella .com": "umbrella"} {
		got := admin.Post("/api/teams.create", map[string]any{"name": name}).Expect(t, http.StatusOK).Data()["team"].(map[string]any)
		if got["subdomain"] != want {
			t.Fatalf("%q: expected subdomain %q, got %v", name, want, got["subdomain"])
		}
	}

	// Members create workspaces only while memberTeamCreate is on.
	f.as(t, f.member).Post("/api/teams.create", map[string]any{"name": "Members"}).Expect(t, http.StatusOK)
	f.team.Set("memberTeamCreate", false)
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	f.as(t, f.member).Post("/api/teams.create", map[string]any{"name": "Members"}).Expect(t, http.StatusForbidden)
	admin.Post("/api/teams.create", map[string]any{"name": "https://evil.test"}).Expect(t, http.StatusBadRequest)
}

func TestTeamsCreateRequiresCloudHosted(t *testing.T) {
	f := setup(t, false)
	f.as(t, f.admin).Post("/api/teams.create", map[string]any{"name": "Initech"}).Expect(t, http.StatusForbidden)
}

func TestTeamUpdate(t *testing.T) {
	f := setup(t, false)
	admin := f.as(t, f.admin)
	update := func(body map[string]any) testutil.Response {
		return admin.Post("/api/team.update", body)
	}

	// should update team details
	res := update(map[string]any{"name": "Initech"}).Expect(t, http.StatusOK)
	if res.Data()["name"] != "Initech" || abilities(t, res)["update"] != true {
		t.Fatalf("unexpected response %v", res.JSON)
	}
	if f.count(t, "events", dbx.HashExp{"name": "teams.update", "modelId": f.team.Id}) != 1 {
		t.Fatal("expected a teams.update event")
	}

	// should allow identical team details, without an event
	update(map[string]any{"name": "Initech"}).Expect(t, http.StatusOK)
	if f.count(t, "events", dbx.HashExp{"name": "teams.update", "modelId": f.team.Id}) != 1 {
		t.Fatal("an unchanged team is not saved")
	}

	// should update team preferences, keeping the others
	update(map[string]any{"preferences": map[string]any{"publicBranding": true}}).Expect(t, http.StatusOK)
	prefs := update(map[string]any{"preferences": map[string]any{"tocPosition": "right"}}).Expect(t, http.StatusOK).Data()["preferences"].(map[string]any)
	if prefs["publicBranding"] != true || prefs["tocPosition"] != "right" {
		t.Fatalf("unexpected preferences %v", prefs)
	}

	// should fail upon sending an unknown preference, a value of the wrong
	// type, or an invalid custom theme color
	update(map[string]any{"preferences": map[string]any{"invalidPreference": true}}).Expect(t, http.StatusBadRequest)
	update(map[string]any{"preferences": map[string]any{"publicBranding": "yes"}}).Expect(t, http.StatusBadRequest)
	update(map[string]any{"preferences": map[string]any{"customTheme": map[string]any{"accent": "#qqqq"}}}).Expect(t, http.StatusBadRequest)

	// should accept a valid custom theme color
	theme := update(map[string]any{"preferences": map[string]any{"customTheme": map[string]any{"accent": "#0366d6", "accentText": "#fff"}}}).
		Expect(t, http.StatusOK).Data()["preferences"].(map[string]any)["customTheme"].(map[string]any)
	if theme["accent"] != "#0366d6" {
		t.Fatalf("unexpected theme %v", theme)
	}

	// A default share expiry needs a plan with advanced security.
	update(map[string]any{"preferences": map[string]any{"defaultShareExpiryDays": 7}}).Expect(t, http.StatusForbidden)
	update(map[string]any{"preferences": map[string]any{"defaultShareExpiryDays": 5}}).Expect(t, http.StatusBadRequest)
	update(map[string]any{"preferences": map[string]any{"defaultShareExpiryDays": 0}}).Expect(t, http.StatusOK)

	// should add and remove the avatar
	if got := update(map[string]any{"avatarUrl": "https://random-url.com"}).Expect(t, http.StatusOK).Data()["avatarUrl"]; got != "https://random-url.com" {
		t.Fatalf("unexpected avatar %v", got)
	}
	if got := update(map[string]any{"avatarUrl": nil}).Expect(t, http.StatusOK).Data()["avatarUrl"]; got != nil {
		t.Fatalf("expected no avatar, got %v", got)
	}

	// should not invalidate request if subdomain is sent as null
	update(map[string]any{"subdomain": nil}).Expect(t, http.StatusOK)

	// should only allow member or viewer as default role
	update(map[string]any{"defaultUserRole": "New name"}).Expect(t, http.StatusBadRequest)
	update(map[string]any{"defaultUserRole": "admin"}).Expect(t, http.StatusBadRequest)
	if got := update(map[string]any{"defaultUserRole": "viewer"}).Expect(t, http.StatusOK).Data()["defaultUserRole"]; got != "viewer" {
		t.Fatalf("unexpected role %v", got)
	}

	// should not allow setting team name to null
	update(map[string]any{"name": nil}).Expect(t, http.StatusBadRequest)
	update(map[string]any{"sharing": nil}).Expect(t, http.StatusBadRequest)

	// should require admin, and authentication
	f.as(t, f.member).Post("/api/team.update", map[string]any{"name": "Members"}).Expect(t, http.StatusForbidden)
	if rec := f.anonymous("/api/team.update", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// teams.update is the same endpoint.
	if got := f.as(t, f.admin).Post("/api/teams.update", map[string]any{"description": "Ours"}).Expect(t, http.StatusOK).Data()["description"]; got != "Ours" {
		t.Fatalf("unexpected description %v", got)
	}

	// A stored value that the validators refuse does not block changes to
	// other settings, as Sequelize validates only changed attributes.
	stored := f.find(t, "teams", f.team.Id)
	stored.Set("name", "www.acme.test")
	if err := f.app.Save(stored); err != nil {
		t.Fatal(err)
	}
	update(map[string]any{"sharing": false}).Expect(t, http.StatusOK)
	update(map[string]any{"name": "https://acme.test"}).Expect(t, http.StatusBadRequest)
}

func TestTeamUpdateAllowedDomains(t *testing.T) {
	f := setup(t, false)
	update := func(domains ...string) testutil.Response {
		if domains == nil {
			domains = []string{}
		}
		return f.as(t, f.admin).Post("/api/team.update", map[string]any{"allowedDomains": domains})
	}
	names := func() []string {
		recs, _ := f.app.FindAllRecords("team_domains", dbx.HashExp{"teamId": f.team.Id})
		var out []string
		for _, r := range recs {
			out = append(out, r.GetString("name"))
		}
		slices.Sort(out)
		return out
	}

	// should add new allowed domains, removing empty string values
	got := update("one.test", "", "two.test", "", "").Expect(t, http.StatusOK).Data()["allowedDomains"].([]any)
	if len(got) != 2 || got[0] != "one.test" || got[1] != "two.test" || !slices.Equal(names(), []string{"one.test", "two.test"}) {
		t.Fatalf("unexpected domains %v %v", got, names())
	}
	old := f.find(t, "team_domains", mustFirst(t, f, "one.test"))

	// should add new allowed domains and remove old ones
	update("two.test", "Three.TEST ").Expect(t, http.StatusOK)
	if !slices.Equal(names(), []string{"three.test", "two.test"}) {
		t.Fatalf("unexpected domains %v", names())
	}
	if f.count(t, "events", dbx.HashExp{"name": "team_domains.delete", "modelId": old.Id}) != 1 ||
		f.count(t, "events", dbx.HashExp{"name": "team_domains.create"}) != 3 {
		t.Fatal("expected team_domains events")
	}

	// Domains must be fully qualified, without a trailing dot, and listed
	// as strings.
	update("localhost").Expect(t, http.StatusBadRequest)
	update("acme.test.").Expect(t, http.StatusBadRequest)
	f.as(t, f.admin).Post("/api/team.update", map[string]any{"allowedDomains": []any{"two.test", nil}}).Expect(t, http.StatusBadRequest)

	// should remove old allowed domains
	if got := update().Expect(t, http.StatusOK).Data()["allowedDomains"].([]any); len(got) != 0 || len(names()) != 0 {
		t.Fatalf("expected no domains, got %v", got)
	}
}

func mustFirst(t *testing.T, f *fixture, name string) string {
	t.Helper()
	rec, err := f.app.FindFirstRecordByFilter("team_domains", "name = {:name}", dbx.Params{"name": name})
	if err != nil {
		t.Fatal(err)
	}
	return rec.Id
}

func TestTeamUpdateDefaultCollection(t *testing.T) {
	f := setup(t, false)
	admin := f.as(t, f.admin)
	collection := admin.Post("/api/collections.create", map[string]any{"name": "Handbook", "permission": "read"}).Expect(t, http.StatusOK).Data()

	// should update default collection
	res := admin.Post("/api/team.update", map[string]any{"defaultCollectionId": collection["id"]}).Expect(t, http.StatusOK)
	if res.Data()["defaultCollectionId"] != collection["id"] {
		t.Fatalf("unexpected default collection %v", res.Data())
	}
	admin.Post("/api/team.update", map[string]any{"defaultCollectionId": "0b4f1c1e-0000-4000-8000-000000000001"}).Expect(t, http.StatusBadRequest)
	if got := admin.Post("/api/team.update", map[string]any{"defaultCollectionId": nil}).Expect(t, http.StatusOK).Data()["defaultCollectionId"]; got != nil {
		t.Fatalf("expected no default collection, got %v", got)
	}
}

func TestTeamUpdateGuestSignin(t *testing.T) {
	f := setup(t, false)
	admin := f.as(t, f.admin)

	// Email sign-in can be turned off while another provider is enabled.
	admin.Post("/api/team.update", map[string]any{"guestSignin": false}).Expect(t, http.StatusOK)
	admin.Post("/api/team.update", map[string]any{"guestSignin": true}).Expect(t, http.StatusOK)
	f.slack.Set("enabled", false)
	if err := f.app.Save(f.slack); err != nil {
		t.Fatal(err)
	}
	admin.Post("/api/team.update", map[string]any{"guestSignin": false}).Expect(t, http.StatusBadRequest)
}

func TestTeamUpdateSubdomainAndAvatarHooks(t *testing.T) {
	f := setup(t, true)
	admin := f.as(t, f.admin)
	testutil.Save(t, f.app, "teams", map[string]any{"name": "Other", "subdomain": "taken"})

	admin.Post("/api/team.update", map[string]any{"subdomain": "taken"}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/team.update", map[string]any{"subdomain": "Upper"}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/team.update", map[string]any{"subdomain": "www"}).Expect(t, http.StatusBadRequest)
	for _, s := range []string{"acme-2", "acme-3", "acme-4", "acme-5"} {
		res := admin.Post("/api/team.update", map[string]any{"subdomain": s}).Expect(t, http.StatusOK)
		if res.Data()["url"] != "https://"+s+".outline.test" {
			t.Fatalf("unexpected url %v", res.Data()["url"])
		}
	}
	if got := f.find(t, "teams", f.team.Id).GetStringSlice("previousSubdomains"); !slices.Equal(got, []string{"acme-2", "acme-3", "acme-4"}) {
		t.Fatalf("expected the last three subdomains, got %v", got)
	}

	// Replacing an avatar uploaded to the workspace deletes the attachment.
	attachment := testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": f.team.Id, "userId": f.admin.Id, "key": "uploads/a/b/avatar.png", "contentType": "image/png", "size": 1, "acl": "public-read",
	})
	admin.Post("/api/team.update", map[string]any{"avatarUrl": "/api/attachments.redirect?id=" + attachment.Id}).Expect(t, http.StatusOK)
	admin.Post("/api/team.update", map[string]any{"avatarUrl": "https://example.com/logo.png"}).Expect(t, http.StatusOK)
	jobs := f.jobs.Named(files.DeleteAttachmentTask)
	if len(jobs) != 1 || jobs[0].(files.DeleteAttachmentProps).AttachmentID != attachment.Id {
		t.Fatalf("expected the old avatar to be deleted, got %v", jobs)
	}
}

func TestTeamsDelete(t *testing.T) {
	f := setup(t, true)
	admin := f.as(t, f.admin)

	// Without email no confirmation is sent, and none is needed.
	admin.Post("/api/teams.requestDelete", nil).Expect(t, http.StatusBadRequest)
	f.as(t, f.member).Post("/api/teams.delete", map[string]any{"code": "x"}).Expect(t, http.StatusForbidden)

	f.enableEmail(t)
	admin.Post("/api/teams.requestDelete", nil).Expect(t, http.StatusOK)
	sent := f.jobs.Named("EmailTask")
	if len(sent) != 1 {
		t.Fatalf("expected an email, got %v", sent)
	}
	props := sent[0].(map[string]any)["props"].(map[string]any)
	code := props["deleteConfirmationCode"].(string)
	if props["to"] != "admin@acme.test" || len(code) != 8 || strings.ContainsAny(code, "lL1iIoO0") || code != strings.ToUpper(code) {
		t.Fatalf("unexpected email props %v", props)
	}

	admin.Post("/api/teams.delete", map[string]any{"code": "WRONG"}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/teams.delete", map[string]any{"code": code}).Expect(t, http.StatusOK)
	if f.find(t, "teams", f.team.Id).GetDateTime("deletedAt").IsZero() || f.count(t, "events", dbx.HashExp{"name": "teams.delete"}) != 1 {
		t.Fatal("expected the team to be deleted with an event")
	}
}

func TestTeamsDeleteRequiresCloudHosted(t *testing.T) {
	f := setup(t, false)
	f.as(t, f.admin).Post("/api/teams.delete", map[string]any{"code": "x"}).Expect(t, http.StatusForbidden)
}
