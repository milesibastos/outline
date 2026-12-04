package groups_test

// Ports server/routes/api/groups/groups.test.ts.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/groups"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app     core.App
	stub    *content.Stub
	handler http.Handler

	team                  *core.Record
	admin, member, other  *core.Record
	otherTeam, otherAdmin *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}}.WithDefaults(app)

	// Registered as in main.go.
	repo.RegisterHooks(app, deps.Events)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited, groups.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	groups.Register(app, deps)

	f := &fixture{app: app, stub: stub}
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.other = testutil.User(t, app, f.team, "other@acme.test", "member")
	f.otherTeam = testutil.Team(t, app, "Globex")
	f.otherAdmin = testutil.User(t, app, f.otherTeam, "admin@globex.test", "admin")
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

// anonymous posts without a session and expects Outline's 401.
func (f *fixture) anonymous(t *testing.T, path string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusUnauthorized || body["error"] != "authentication_required" {
		t.Fatalf("%s: expected authentication_required, got %d: %s", path, rec.Code, rec.Body)
	}
}

var groupNames = 0

// group creates a group in team, created by its admin.
func (f *fixture) group(t *testing.T, team *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	groupNames++
	creator := f.admin
	if team.Id == f.otherTeam.Id {
		creator = f.otherAdmin
	}
	data := map[string]any{"name": fmt.Sprintf("Group %d", groupNames), "teamId": team.Id, "createdById": creator.Id}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "groups", data)
}

// addMember adds user to the group with a permission (member when empty).
func (f *fixture) addMember(t *testing.T, group, user *core.Record, permission string) *core.Record {
	t.Helper()
	if permission == "" {
		permission = "member"
	}
	return testutil.Save(t, f.app, "group_users", map[string]any{
		"groupId": group.Id, "userId": user.Id, "createdById": f.admin.Id, "permission": permission,
	})
}

// provider creates an authentication provider for team.
func (f *fixture) provider(t *testing.T, team *core.Record, name string) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, "authentication_providers", map[string]any{
		"name": name, "providerId": team.Id + "-" + name, "teamId": team.Id, "enabled": true,
	})
}

// sync links a group to an external group of the provider.
func (f *fixture) sync(t *testing.T, group, provider *core.Record, externalID string) {
	t.Helper()
	testutil.Save(t, f.app, "external_groups", map[string]any{
		"externalId": externalID, "name": group.GetString("name"), "groupId": group.Id,
		"authenticationProviderId": provider.Id, "teamId": group.GetString("teamId"),
	})
}

func (f *fixture) reload(t *testing.T, rec *core.Record) *core.Record {
	t.Helper()
	fresh, err := f.app.FindRecordById(rec.Collection().Name, rec.Id)
	if err != nil {
		t.Fatal(err)
	}
	return fresh
}

func (f *fixture) count(t *testing.T, collection string, where dbx.HashExp) int {
	t.Helper()
	var n int
	if err := f.app.DB().Select("count(*)").From(collection).Where(where).Row(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// setUpdatedAt backdates a group, as the Node tests' bulkUpdate does.
func (f *fixture) setUpdatedAt(t *testing.T, group *core.Record, at string) {
	t.Helper()
	if _, err := f.app.DB().Update("groups", dbx.Params{"updatedAt": at}, dbx.HashExp{"id": group.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
}

func list(v any) []map[string]any {
	items, _ := v.([]any)
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i], _ = it.(map[string]any)
	}
	return out
}

func ids(items []map[string]any, key string) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i], _ = it[key].(string)
	}
	return out
}

// groupIDs are the ids of the groups a groups.list response returns.
func groupIDs(res testutil.Response) []string { return ids(list(res.Data()["groups"]), "id") }

// total is the pagination total of a response.
func total(res testutil.Response) any { return res.JSON["pagination"].(map[string]any)["total"] }

func policies(res testutil.Response) []map[string]any { return list(res.JSON["policies"]) }

func abilities(p map[string]any) map[string]any { a, _ := p["abilities"].(map[string]any); return a }

// --- groups.create ---------------------------------------------------------

func TestCreate(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)

	res := admin.Post("/api/groups.create", map[string]any{
		"name": "hello I am a group", "description": "A group description", "externalId": "123",
	}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["name"] != "hello I am a group" || data["description"] != "A group description" || data["externalId"] != "123" {
		t.Fatalf("unexpected group: %v", data)
	}
	if data["memberCount"] != float64(0) || data["disableMentions"] != false || data["icon"] != nil {
		t.Fatalf("unexpected defaults: %v", data)
	}
	if p := policies(res); len(p) != 1 || abilities(p[0])["update"] != true || abilities(p[0])["delete"] != true {
		t.Fatalf("unexpected policies: %v", p)
	}
	if n := f.count(t, "events", dbx.HashExp{"name": "groups.create", "modelId": data["id"]}); n != 1 {
		t.Fatalf("expected one groups.create event, got %d", n)
	}

	t.Run("with an icon and color", func(t *testing.T) {
		data := admin.Post("/api/groups.create", map[string]any{"name": "Design", "icon": "beaker", "color": "#FF5C80"}).
			Expect(t, http.StatusOK).Data()
		if data["icon"] != "beaker" || data["color"] != "#FF5C80" {
			t.Fatalf("unexpected group: %v", data)
		}
	})

	t.Run("not an invalid color", func(t *testing.T) {
		admin.Post("/api/groups.create", map[string]any{"name": "Design 2", "color": "red"}).Expect(t, http.StatusBadRequest)
	})

	t.Run("not an invalid icon", func(t *testing.T) {
		res := admin.Post("/api/groups.create", map[string]any{"name": "Design 3", "icon": "nonsRence"}).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "icon: Invalid input" {
			t.Fatalf("unexpected error: %v", res.JSON)
		}
	})

	t.Run("not by a member", func(t *testing.T) {
		f.as(t, f.member).Post("/api/groups.create", map[string]any{"name": "Mine"}).Expect(t, http.StatusForbidden)
	})

	t.Run("not a name in use, ignoring case", func(t *testing.T) {
		res := admin.Post("/api/groups.create", map[string]any{"name": "DESIGN"}).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "The name of this group is already in use (isUniqueNameInTeam)" {
			t.Fatalf("unexpected error: %v", res.JSON)
		}
	})

	t.Run("not a name in use, ignoring the case of non-ASCII letters", func(t *testing.T) {
		admin.Post("/api/groups.create", map[string]any{"name": "Équipe"}).Expect(t, http.StatusOK)
		res := admin.Post("/api/groups.create", map[string]any{"name": "équipe"}).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "The name of this group is already in use (isUniqueNameInTeam)" {
			t.Fatalf("unexpected error: %v", res.JSON)
		}
	})

	t.Run("not a name with a URL", func(t *testing.T) {
		admin.Post("/api/groups.create", map[string]any{"name": "Team www.acme.com"}).Expect(t, http.StatusBadRequest)
	})
}

// A group stored before a validation existed, as an import can bring in, is
// validated only on the attributes a save changes.
func TestLegacyGroup(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)
	g := f.group(t, f.team, nil)
	_, err := f.app.DB().Update("groups", dbx.Params{"name": "Team www.acme.com"}, dbx.HashExp{"id": g.Id}).Execute()
	if err != nil {
		t.Fatal(err)
	}

	data := admin.Post("/api/groups.update", map[string]any{"id": g.Id, "disableMentions": true}).Expect(t, http.StatusOK).Data()
	if data["disableMentions"] != true {
		t.Fatalf("unexpected group: %v", data)
	}
	admin.Post("/api/groups.update", map[string]any{"id": g.Id, "name": "Team www.acme.org"}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/groups.delete", map[string]any{"id": g.Id}).Expect(t, http.StatusOK)
}

// --- groups.update ---------------------------------------------------------

func TestUpdate(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)

	t.Run("requires authentication", func(t *testing.T) {
		f.anonymous(t, "/api/groups.update")
	})

	t.Run("requires admin", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.as(t, f.member).Post("/api/groups.update", map[string]any{"id": g.Id, "name": "Test"}).Expect(t, http.StatusForbidden)
	})

	t.Run("requires authorization", func(t *testing.T) {
		g := f.group(t, f.otherTeam, nil)
		admin.Post("/api/groups.update", map[string]any{"id": g.Id, "name": "Test"}).Expect(t, http.StatusForbidden)
	})

	t.Run("allows admin to edit a group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		data := admin.Post("/api/groups.update", map[string]any{"id": g.Id, "name": "Test", "externalId": "123"}).
			Expect(t, http.StatusOK).Data()
		if data["name"] != "Test" || data["externalId"] != "123" {
			t.Fatalf("unexpected group: %v", data)
		}
		if n := f.count(t, "events", dbx.HashExp{"name": "groups.update", "modelId": g.Id}); n != 1 {
			t.Fatalf("expected one groups.update event, got %d", n)
		}
	})

	t.Run("allows admin to change the icon and color", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		data := admin.Post("/api/groups.update", map[string]any{"id": g.Id, "icon": "😀", "color": nil}).
			Expect(t, http.StatusOK).Data()
		if data["icon"] != "😀" || data["color"] != nil {
			t.Fatalf("unexpected group: %v", data)
		}
	})

	t.Run("allows admin to remove the icon", func(t *testing.T) {
		g := f.group(t, f.team, map[string]any{"icon": "beaker", "color": "#FF5C80"})
		data := admin.Post("/api/groups.update", map[string]any{"id": g.Id, "icon": nil, "color": nil}).
			Expect(t, http.StatusOK).Data()
		if data["icon"] != nil || data["color"] != nil {
			t.Fatalf("unexpected group: %v", data)
		}
	})

	t.Run("allows group admin to edit a group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.member.Id, "permission": "admin"}).
			Expect(t, http.StatusOK)
		data := f.as(t, f.member).Post("/api/groups.update", map[string]any{"id": g.Id, "name": "Test by Group Admin"}).
			Expect(t, http.StatusOK).Data()
		if data["name"] != "Test by Group Admin" {
			t.Fatalf("unexpected group: %v", data)
		}
	})

	t.Run("does not create an event if the update is a noop", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		data := admin.Post("/api/groups.update", map[string]any{"id": g.Id, "name": g.GetString("name")}).
			Expect(t, http.StatusOK).Data()
		if data["name"] != g.GetString("name") {
			t.Fatalf("unexpected group: %v", data)
		}
		if n := f.count(t, "events", dbx.HashExp{"name": "groups.update", "modelId": g.Id}); n != 0 {
			t.Fatalf("expected no groups.update event, got %d", n)
		}
	})

	t.Run("fails with validation error when name already taken", func(t *testing.T) {
		f.group(t, f.team, map[string]any{"name": "test"})
		g := f.group(t, f.team, nil)
		res := admin.Post("/api/groups.update", map[string]any{"id": g.Id, "name": "TEST"}).Expect(t, http.StatusBadRequest)
		if res.JSON["error"] != "validation_error" || res.JSON["message"] != "The name of this group is already in use (isUniqueNameInTeam)" {
			t.Fatalf("unexpected error: %v", res.JSON)
		}
	})
}

func TestUpdateSyncedGroup(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)
	g := f.group(t, f.team, map[string]any{"name": "Synced", "description": "Synced description"})
	f.sync(t, g, f.provider(t, f.team, "google"), "ext-1")

	t.Run("does not allow changing the name", func(t *testing.T) {
		res := admin.Post("/api/groups.update", map[string]any{"id": g.Id, "name": "Renamed"}).Expect(t, http.StatusBadRequest)
		if msg, _ := res.JSON["message"].(string); !strings.Contains(msg, "name of a group synced") {
			t.Fatalf("unexpected error: %v", res.JSON)
		}
	})

	t.Run("does not allow changing the description", func(t *testing.T) {
		res := admin.Post("/api/groups.update", map[string]any{"id": g.Id, "description": "Changed description"}).
			Expect(t, http.StatusBadRequest)
		if msg, _ := res.JSON["message"].(string); !strings.Contains(msg, "description of a group synced") {
			t.Fatalf("unexpected error: %v", res.JSON)
		}
	})

	t.Run("allows updating other fields when name and description are unchanged", func(t *testing.T) {
		res := admin.Post("/api/groups.update", map[string]any{
			"id": g.Id, "name": "Synced", "description": "Synced description", "disableMentions": true,
		}).Expect(t, http.StatusOK)
		data := res.Data()
		if data["disableMentions"] != true {
			t.Fatalf("unexpected group: %v", data)
		}
		eg, _ := data["externalGroup"].(map[string]any)
		if eg["externalId"] != "ext-1" || eg["provider"] != "google" || eg["displayName"] != "Google" {
			t.Fatalf("unexpected external group: %v", data["externalGroup"])
		}

		// A synced group cannot be deleted.
		if a := abilities(policies(res)[0]); a["update"] != true || a["delete"] != false {
			t.Fatalf("unexpected abilities: %v", a)
		}
	})

	t.Run("allows changing the icon and color", func(t *testing.T) {
		data := admin.Post("/api/groups.update", map[string]any{"id": g.Id, "icon": "beaker", "color": "#FF5C80"}).
			Expect(t, http.StatusOK).Data()
		if data["icon"] != "beaker" || data["color"] != "#FF5C80" {
			t.Fatalf("unexpected group: %v", data)
		}
	})
}

// --- groups.list -----------------------------------------------------------

func TestList(t *testing.T) {
	t.Run("requires authentication", func(t *testing.T) {
		f := setup(t)
		f.anonymous(t, "/api/groups.list")
	})

	t.Run("returns groups with memberships preloaded", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.member, "")
		res := f.as(t, f.member).Post("/api/groups.list", nil).Expect(t, http.StatusOK)
		data := res.Data()
		if n := total(res); n != float64(1) {
			t.Fatalf("unexpected total: %v", n)
		}
		if got := ids(list(data["groups"]), "id"); !slices.Equal(got, []string{g.Id}) {
			t.Fatalf("unexpected groups: %v", got)
		}
		members := list(data["groupMemberships"])
		if len(members) != 1 || members[0]["groupId"] != g.Id || members[0]["user"].(map[string]any)["id"] != f.member.Id {
			t.Fatalf("unexpected memberships: %v", members)
		}
		if p := policies(res); len(p) != 1 || abilities(p[0])["read"] != true || abilities(p[0])["update"] != false {
			t.Fatalf("unexpected policies: %v", p)
		}
	})

	t.Run("returns groups when membership user is deleted", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.other, "")
		f.addMember(t, g, f.member, "")
		f.other.Set("deletedAt", types.NowDateTime())
		if err := f.app.Save(f.other); err != nil {
			t.Fatal(err)
		}
		res := f.as(t, f.member).Post("/api/groups.list", nil).Expect(t, http.StatusOK)
		data := res.Data()
		if got := ids(list(data["groups"]), "id"); !slices.Equal(got, []string{g.Id}) {
			t.Fatalf("unexpected groups: %v", got)
		}
		if got := ids(list(data["groupMemberships"]), "userId"); !slices.Equal(got, []string{f.member.Id}) {
			t.Fatalf("unexpected memberships: %v", got)
		}
		if g := list(data["groups"])[0]; g["memberCount"] != float64(1) {
			t.Fatalf("deleted users count as members: %v", g)
		}
	})

	t.Run("returns groups only to which a given user has been added", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, f.team, nil)
		another := f.group(t, f.team, nil)
		f.addMember(t, g, f.member, "")
		f.addMember(t, g, f.other, "")

		// Adding members touched g, so it is the most recently updated.
		f.setUpdatedAt(t, g, "2020-01-01 00:00:00.000Z")
		member := f.as(t, f.member)

		res := member.Post("/api/groups.list", nil).Expect(t, http.StatusOK)
		data := res.Data()
		if got := ids(list(data["groups"]), "id"); !slices.Equal(got, []string{another.Id, g.Id}) {
			t.Fatalf("unexpected groups: %v", got)
		}
		users := ids(list(data["groupMemberships"]), "userId")
		slices.Sort(users)
		want := []string{f.member.Id, f.other.Id}
		slices.Sort(want)
		if !slices.Equal(users, want) || len(policies(res)) != 2 {
			t.Fatalf("unexpected memberships %v or policies %v", users, policies(res))
		}

		res = member.Post("/api/groups.list", map[string]any{"userId": f.member.Id}).Expect(t, http.StatusOK)
		data = res.Data()
		if got := ids(list(data["groups"]), "id"); !slices.Equal(got, []string{g.Id}) || total(res) != float64(1) {
			t.Fatalf("unexpected groups: %v", got)
		}
		if got := ids(list(data["groupMemberships"]), "groupId"); !slices.Equal(got, []string{g.Id, g.Id}) {
			t.Fatalf("unexpected memberships: %v", got)
		}
	})

	t.Run("returns at most six members of each group, admins first", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, f.team, nil)
		for i := range 7 {
			f.addMember(t, g, testutil.User(t, f.app, f.team, fmt.Sprintf("m%d@acme.test", i), "member"), "")
		}
		f.addMember(t, g, f.member, "admin")
		members := list(f.as(t, f.member).Post("/api/groups.list", nil).Expect(t, http.StatusOK).Data()["groupMemberships"])
		if len(members) != 6 || members[0]["userId"] != f.member.Id || members[0]["permission"] != "admin" {
			t.Fatalf("unexpected memberships: %v", members)
		}
	})

	t.Run("finds a group by its name", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, f.team, nil)
		f.group(t, f.team, nil)
		res := f.as(t, f.member).Post("/api/groups.list", map[string]any{"name": g.GetString("name")}).Expect(t, http.StatusOK)
		if got := groupIDs(res); !slices.Equal(got, []string{g.Id}) {
			t.Fatalf("unexpected groups: %v", got)
		}
	})

	t.Run("finds groups matching a query", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, f.team, map[string]any{"name": "Engineering"})
		f.group(t, f.team, map[string]any{"name": "Design"})
		res := f.as(t, f.member).Post("/api/groups.list", map[string]any{"query": "GINE"}).Expect(t, http.StatusOK)
		if got := groupIDs(res); !slices.Equal(got, []string{g.Id}) {
			t.Fatalf("unexpected groups: %v", got)
		}
	})

	t.Run("finds a group by its externalId", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, f.team, map[string]any{"externalId": "123"})
		f.group(t, f.team, nil)
		res := f.as(t, f.member).Post("/api/groups.list", map[string]any{"externalId": "123"}).Expect(t, http.StatusOK)
		if got := groupIDs(res); !slices.Equal(got, []string{g.Id}) {
			t.Fatalf("unexpected groups: %v", got)
		}
	})

	t.Run("returns the total even when the limit is less", func(t *testing.T) {
		f := setup(t)
		f.group(t, f.team, nil)
		f.group(t, f.team, nil)
		res := f.as(t, f.member).Post("/api/groups.list", map[string]any{"limit": 1}).Expect(t, http.StatusOK)
		if n := total(res); n != float64(2) || len(list(res.Data()["groups"])) != 1 {
			t.Fatalf("unexpected page: %v", res.JSON)
		}
	})

	t.Run("does not return groups from other teams when filtering by source", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, f.team, nil)
		f.sync(t, g, f.provider(t, f.team, "google"), "ext-1")
		other := f.group(t, f.otherTeam, nil)
		f.sync(t, other, f.provider(t, f.otherTeam, "google"), "ext-2")
		manual := f.group(t, f.team, nil)
		member := f.as(t, f.member)

		res := member.Post("/api/groups.list", map[string]any{"source": "google"}).Expect(t, http.StatusOK)
		if got := groupIDs(res); !slices.Equal(got, []string{g.Id}) {
			t.Fatalf("unexpected groups: %v", got)
		}
		res = member.Post("/api/groups.list", map[string]any{"source": "manual"}).Expect(t, http.StatusOK)
		if got := groupIDs(res); !slices.Equal(got, []string{manual.Id}) {
			t.Fatalf("unexpected manual groups: %v", got)
		}
		res = member.Post("/api/groups.list", map[string]any{"sort": "source", "direction": "ASC"}).Expect(t, http.StatusOK)
		if got := groupIDs(res); !slices.Equal(got, []string{g.Id, manual.Id}) {
			t.Fatalf("unexpected order by source: %v", got)
		}
	})

	t.Run("combines userId and provider source filters", func(t *testing.T) {
		f := setup(t)
		memberGroup := f.group(t, f.team, nil)
		otherGroup := f.group(t, f.team, nil)
		f.addMember(t, memberGroup, f.member, "")
		provider := f.provider(t, f.team, "google")
		f.sync(t, memberGroup, provider, memberGroup.Id)
		f.sync(t, otherGroup, provider, otherGroup.Id)
		res := f.as(t, f.member).Post("/api/groups.list", map[string]any{"userId": f.member.Id, "source": "google"}).
			Expect(t, http.StatusOK)
		if got := groupIDs(res); !slices.Equal(got, []string{memberGroup.Id}) {
			t.Fatalf("unexpected groups: %v", got)
		}
	})

	t.Run("refuses an unknown sort", func(t *testing.T) {
		f := setup(t)
		f.as(t, f.member).Post("/api/groups.list", map[string]any{"sort": "nope"}).Expect(t, http.StatusBadRequest)
		f.as(t, f.member).Post("/api/groups.list", map[string]any{"sort": ""}).Expect(t, http.StatusBadRequest)
	})

	t.Run("names a provider by its configured display name", func(t *testing.T) {
		f := setup(t)
		accounts, err := f.app.FindCollectionByNameOrId("accounts")
		if err != nil {
			t.Fatal(err)
		}
		accounts.OAuth2.Providers = append(accounts.OAuth2.Providers, core.OAuth2ProviderConfig{
			Name: "oidc", ClientId: "client", ClientSecret: "secret", DisplayName: "Okta",
			AuthURL: "https://idp.test/auth", TokenURL: "https://idp.test/token", UserInfoURL: "https://idp.test/userinfo",
		})
		if err := f.app.Save(accounts); err != nil {
			t.Fatal(err)
		}
		g := f.group(t, f.team, nil)
		f.sync(t, g, f.provider(t, f.team, "oidc"), "ext-oidc")
		data := f.as(t, f.member).Post("/api/groups.info", map[string]any{"id": g.Id}).Expect(t, http.StatusOK).Data()
		if eg, _ := data["externalGroup"].(map[string]any); eg["displayName"] != "Okta" {
			t.Fatalf("unexpected external group: %v", data["externalGroup"])
		}
	})

	t.Run("presents an external group whose provider is gone", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, f.team, nil)
		provider := f.provider(t, f.team, "google")
		f.sync(t, g, provider, "ext-gone")
		if _, err := f.app.DB().Delete("authentication_providers", dbx.HashExp{"id": provider.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		data := f.as(t, f.member).Post("/api/groups.info", map[string]any{"id": g.Id}).Expect(t, http.StatusOK).Data()
		if eg, _ := data["externalGroup"].(map[string]any); eg["externalId"] != "ext-gone" || eg["provider"] != nil {
			t.Fatalf("unexpected external group: %v", data["externalGroup"])
		}
	})
}

// --- groups.info -----------------------------------------------------------

func TestInfo(t *testing.T) {
	f := setup(t)

	t.Run("returns group if admin", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		if data := f.as(t, f.admin).Post("/api/groups.info", map[string]any{"id": g.Id}).Expect(t, http.StatusOK).Data(); data["id"] != g.Id {
			t.Fatalf("unexpected group: %v", data)
		}
	})

	t.Run("returns group with externalId", func(t *testing.T) {
		g := f.group(t, f.team, map[string]any{"externalId": "456"})
		if data := f.as(t, f.admin).Post("/api/groups.info", map[string]any{"externalId": "456"}).Expect(t, http.StatusOK).Data(); data["id"] != g.Id {
			t.Fatalf("unexpected group: %v", data)
		}
	})

	t.Run("returns group if member", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.member, "")
		if data := f.as(t, f.member).Post("/api/groups.info", map[string]any{"id": g.Id}).Expect(t, http.StatusOK).Data(); data["id"] != g.Id {
			t.Fatalf("unexpected group: %v", data)
		}
	})

	t.Run("returns group if non-member, non-admin", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		if data := f.as(t, f.other).Post("/api/groups.info", map[string]any{"id": g.Id}).Expect(t, http.StatusOK).Data(); data["id"] != g.Id {
			t.Fatalf("unexpected group: %v", data)
		}
	})

	t.Run("requires authentication", func(t *testing.T) {
		f.anonymous(t, "/api/groups.info")
	})

	t.Run("requires authorization", func(t *testing.T) {
		g := f.group(t, f.otherTeam, nil)
		f.as(t, f.member).Post("/api/groups.info", map[string]any{"id": g.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("not for guests", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		guest := testutil.User(t, f.app, f.team, "guest@acme.test", "guest")
		f.as(t, guest).Post("/api/groups.info", map[string]any{"id": g.Id}).Expect(t, http.StatusForbidden)
		f.as(t, guest).Post("/api/groups.list", nil).Expect(t, http.StatusForbidden)
	})
}

// --- groups.delete and deleteAll -------------------------------------------

func TestDelete(t *testing.T) {
	f := setup(t)

	t.Run("requires authentication", func(t *testing.T) {
		f.anonymous(t, "/api/groups.delete")
	})

	t.Run("requires admin", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.as(t, f.member).Post("/api/groups.delete", map[string]any{"id": g.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("requires authorization", func(t *testing.T) {
		g := f.group(t, f.otherTeam, nil)
		f.as(t, f.admin).Post("/api/groups.delete", map[string]any{"id": g.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("allows admin to delete a group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.member, "")
		res := f.as(t, f.admin).Post("/api/groups.delete", map[string]any{"id": g.Id}).Expect(t, http.StatusOK)
		if res.JSON["success"] != true {
			t.Fatalf("unexpected body: %v", res.JSON)
		}
		if f.reload(t, g).GetDateTime("deletedAt").IsZero() {
			t.Fatal("group not deleted")
		}
		if n := f.count(t, "events", dbx.HashExp{"name": "groups.delete", "modelId": g.Id}); n != 1 {
			t.Fatalf("expected one groups.delete event, got %d", n)
		}
		last := f.stub.Disconnected[len(f.stub.Disconnected)-1]
		if !slices.Equal(last.UserIDs, []string{f.member.Id}) {
			t.Fatalf("members not disconnected: %v", f.stub.Disconnected)
		}

		// A deleted group is gone for everyone.
		f.as(t, f.admin).Post("/api/groups.info", map[string]any{"id": g.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("not a synced group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.sync(t, g, f.provider(t, f.team, "slack"), "ext-del")
		f.as(t, f.admin).Post("/api/groups.delete", map[string]any{"id": g.Id}).Expect(t, http.StatusForbidden)
	})
}

func TestDeleteAll(t *testing.T) {
	f := setup(t)
	provider := f.provider(t, f.team, "google")

	t.Run("requires admin", func(t *testing.T) {
		f.as(t, f.member).Post("/api/groups.deleteAll", map[string]any{"authenticationProviderId": provider.Id}).
			Expect(t, http.StatusForbidden)
	})

	t.Run("requires a provider of the workspace", func(t *testing.T) {
		other := f.provider(t, f.otherTeam, "google")
		f.as(t, f.admin).Post("/api/groups.deleteAll", map[string]any{"authenticationProviderId": other.Id}).
			Expect(t, http.StatusForbidden)
	})

	t.Run("deletes synced groups and emits a delete event for each", func(t *testing.T) {
		synced := f.group(t, f.team, nil)
		unsynced := f.group(t, f.team, nil)
		f.sync(t, synced, provider, "ext-1")
		res := f.as(t, f.admin).Post("/api/groups.deleteAll", map[string]any{"authenticationProviderId": provider.Id}).
			Expect(t, http.StatusOK)
		if res.JSON["success"] != true {
			t.Fatalf("unexpected body: %v", res.JSON)
		}
		if f.reload(t, synced).GetDateTime("deletedAt").IsZero() || !f.reload(t, unsynced).GetDateTime("deletedAt").IsZero() {
			t.Fatal("expected only the synced group to be deleted")
		}
		var modelIDs []string
		err := f.app.DB().Select("modelId").From("events").
			Where(dbx.HashExp{"name": "groups.delete", "teamId": f.team.Id}).Column(&modelIDs)
		if err != nil || !slices.Equal(modelIDs, []string{synced.Id}) {
			t.Fatalf("unexpected delete events: %v %v", modelIDs, err)
		}
	})
}

// --- groups.memberships ----------------------------------------------------

func TestMemberships(t *testing.T) {
	f := setup(t)

	t.Run("returns members in a group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.member, "")
		data := f.as(t, f.member).Post("/api/groups.memberships", map[string]any{"id": g.Id}).Expect(t, http.StatusOK).Data()
		if got := ids(list(data["users"]), "id"); !slices.Equal(got, []string{f.member.Id}) {
			t.Fatalf("unexpected users: %v", got)
		}
		members := list(data["groupMemberships"])
		if len(members) != 1 || members[0]["user"].(map[string]any)["id"] != f.member.Id ||
			members[0]["id"] != f.member.Id+"-"+g.Id {
			t.Fatalf("unexpected memberships: %v", members)
		}
	})

	t.Run("returns the user that added each member", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.member, "")
		data := f.as(t, f.member).Post("/api/groups.memberships", map[string]any{"id": g.Id}).Expect(t, http.StatusOK).Data()
		m := list(data["groupMemberships"])[0]
		if m["createdById"] != f.admin.Id || m["createdBy"].(map[string]any)["id"] != f.admin.Id || m["createdAt"] == nil {
			t.Fatalf("unexpected membership: %v", m)
		}
	})

	t.Run("filters members by name and leaves out deleted users", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		named := func(name, team string) *core.Record {
			team1 := f.team
			if team == "other" {
				team1 = f.otherTeam
			}
			return testutil.Save(t, f.app, "users", map[string]any{
				"name": name, "email": strings.ReplaceAll(name, " ", "") + "@x.test", "teamId": team1.Id, "role": "member",
			})
		}
		match := named("Findable", "")
		elsewhere := named("Won't find", "other")
		deleted := named("Findable deleted", "")
		for _, u := range []*core.Record{match, elsewhere, deleted} {
			f.addMember(t, g, u, "")
		}
		deleted.Set("deletedAt", types.NowDateTime())
		if err := f.app.Save(deleted); err != nil {
			t.Fatal(err)
		}
		res := f.as(t, f.member).Post("/api/groups.memberships", map[string]any{"id": g.Id, "query": "findA"}).Expect(t, http.StatusOK)
		if got := ids(list(res.Data()["users"]), "id"); !slices.Equal(got, []string{match.Id}) {
			t.Fatalf("unexpected users: %v", got)
		}
		if n := total(res); n != float64(1) {
			t.Fatalf("unexpected total: %v", n)
		}
	})

	t.Run("filters members by permission", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.member, "admin")
		f.addMember(t, g, f.other, "")
		data := f.as(t, f.member).Post("/api/groups.memberships", map[string]any{"id": g.Id, "permission": "admin"}).
			Expect(t, http.StatusOK).Data()
		if got := ids(list(data["users"]), "id"); !slices.Equal(got, []string{f.member.Id}) {
			t.Fatalf("unexpected users: %v", got)
		}
	})

	t.Run("requires authentication", func(t *testing.T) {
		f.anonymous(t, "/api/groups.memberships")
	})

	t.Run("requires authorization", func(t *testing.T) {
		g := f.group(t, f.otherTeam, nil)
		f.as(t, f.member).Post("/api/groups.memberships", map[string]any{"id": g.Id}).Expect(t, http.StatusForbidden)
	})
}

// --- groups.add_user, remove_user and update_user --------------------------

func TestAddUser(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)

	t.Run("does not allow adding a guest", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		guest := testutil.User(t, f.app, f.team, "guest@acme.test", "guest")
		res := admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": guest.Id}).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "Guests cannot be added to groups" || f.count(t, "group_users", dbx.HashExp{"groupId": g.Id}) != 0 {
			t.Fatalf("unexpected result: %v", res.JSON)
		}
	})

	t.Run("adds user to group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.setUpdatedAt(t, g, "2020-01-01 00:00:00.000Z")
		data := admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.admin.Id}).Expect(t, http.StatusOK).Data()
		if f.count(t, "group_users", dbx.HashExp{"groupId": g.Id}) != 1 {
			t.Fatal("member not added")
		}
		g = f.reload(t, g)
		if g.GetDateTime("updatedAt").String() <= "2020-01-01 00:00:00.000Z" {
			t.Fatalf("group not touched: %v", g.GetDateTime("updatedAt"))
		}
		group := list(data["groups"])[0]
		if group["updatedAt"] != g.GetDateTime("updatedAt").Time().UTC().Format("2006-01-02T15:04:05.000Z") || group["memberCount"] != float64(1) {
			t.Fatalf("unexpected group: %v", group)
		}
		m := list(data["groupMemberships"])[0]
		if m["permission"] != "member" || m["user"].(map[string]any)["id"] != f.admin.Id {
			t.Fatalf("unexpected membership: %v", m)
		}
		var ev struct {
			ModelID string `db:"modelId"`
			UserID  string `db:"userId"`
		}
		err := f.app.DB().Select("modelId", "userId").From("events").Where(dbx.HashExp{"name": "groups.add_user"}).
			OrderBy("createdAt DESC").Limit(1).One(&ev)
		if err != nil || ev.ModelID != g.Id || ev.UserID != f.admin.Id {
			t.Fatalf("unexpected event: %+v %v", ev, err)
		}
	})

	t.Run("does not update the group when the user is already a member", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.admin, "")
		f.setUpdatedAt(t, g, "2020-01-01 00:00:00.000Z")
		admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.admin.Id}).Expect(t, http.StatusOK)
		if got := f.reload(t, g).GetDateTime("updatedAt").String(); got != "2020-01-01 00:00:00.000Z" {
			t.Fatalf("group touched: %v", got)
		}
	})

	t.Run("adds user to group as admin", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		data := admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.member.Id, "permission": "admin"}).
			Expect(t, http.StatusOK).Data()
		if m := list(data["groupMemberships"])[0]; m["permission"] != "admin" {
			t.Fatalf("unexpected membership: %v", m)
		}
	})

	t.Run("preserves the existing permission when permission is omitted", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		m := f.addMember(t, g, f.member, "admin")
		data := admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.member.Id}).Expect(t, http.StatusOK).Data()
		if got := list(data["groupMemberships"])[0]; got["permission"] != "admin" || f.reload(t, m).GetString("permission") != "admin" {
			t.Fatalf("unexpected membership: %v", got)
		}
	})

	t.Run("updates the existing permission when permission is provided", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		m := f.addMember(t, g, f.member, "admin")
		admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.member.Id, "permission": "member"}).Expect(t, http.StatusOK)
		if got := f.reload(t, m).GetString("permission"); got != "member" {
			t.Fatalf("unexpected permission: %v", got)
		}
	})

	t.Run("requires authentication", func(t *testing.T) {
		f.anonymous(t, "/api/groups.add_user")
	})

	t.Run("requires user in team", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		res := admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.otherAdmin.Id}).Expect(t, http.StatusForbidden)
		if res.JSON["error"] != "authorization_error" || res.JSON["message"] != "Authorization error" {
			t.Fatalf("unexpected body: %v", res.JSON)
		}
	})

	t.Run("requires admin", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		res := f.as(t, f.member).Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.other.Id}).Expect(t, http.StatusForbidden)
		if res.JSON["error"] != "authorization_error" {
			t.Fatalf("unexpected body: %v", res.JSON)
		}
	})

	t.Run("not to a synced group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.sync(t, g, f.provider(t, f.team, "azure"), "ext-add")
		admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.member.Id}).Expect(t, http.StatusBadRequest)
	})
}

func TestRemoveUser(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)

	t.Run("removes user from group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		admin.Post("/api/groups.add_user", map[string]any{"id": g.Id, "userId": f.admin.Id}).Expect(t, http.StatusOK)
		f.setUpdatedAt(t, g, "2020-01-01 00:00:00.000Z")
		disconnects := len(f.stub.Disconnected)
		data := admin.Post("/api/groups.remove_user", map[string]any{"id": g.Id, "userId": f.admin.Id}).Expect(t, http.StatusOK).Data()
		if f.count(t, "group_users", dbx.HashExp{"groupId": g.Id}) != 0 {
			t.Fatal("member not removed")
		}
		g = f.reload(t, g)
		if g.GetDateTime("updatedAt").String() <= "2020-01-01 00:00:00.000Z" {
			t.Fatal("group not touched")
		}
		if group := list(data["groups"])[0]; group["updatedAt"] != g.GetDateTime("updatedAt").Time().UTC().Format("2006-01-02T15:04:05.000Z") {
			t.Fatalf("unexpected group: %v", group)
		}
		if n := f.count(t, "events", dbx.HashExp{"name": "groups.remove_user", "modelId": g.Id, "userId": f.admin.Id}); n != 1 {
			t.Fatalf("expected one groups.remove_user event, got %d", n)
		}
		if len(f.stub.Disconnected) != disconnects+1 {
			t.Fatal("removed member not disconnected")
		}
	})

	t.Run("requires authentication", func(t *testing.T) {
		f.anonymous(t, "/api/groups.remove_user")
	})

	t.Run("requires user in team", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		res := admin.Post("/api/groups.remove_user", map[string]any{"id": g.Id, "userId": f.otherAdmin.Id}).Expect(t, http.StatusForbidden)
		if res.JSON["error"] != "authorization_error" {
			t.Fatalf("unexpected body: %v", res.JSON)
		}
	})

	t.Run("requires admin", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.as(t, f.member).Post("/api/groups.remove_user", map[string]any{"id": g.Id, "userId": f.other.Id}).Expect(t, http.StatusForbidden)
	})
}

func TestUpdateUser(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)

	t.Run("updates user role in group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.member, "")
		data := admin.Post("/api/groups.update_user", map[string]any{"id": g.Id, "userId": f.member.Id, "permission": "admin"}).
			Expect(t, http.StatusOK).Data()
		if m := list(data["groupMemberships"])[0]; m["permission"] != "admin" {
			t.Fatalf("unexpected membership: %v", m)
		}
		data = admin.Post("/api/groups.update_user", map[string]any{"id": g.Id, "userId": f.member.Id, "permission": "member"}).
			Expect(t, http.StatusOK).Data()
		if m := list(data["groupMemberships"])[0]; m["permission"] != "member" {
			t.Fatalf("unexpected membership: %v", m)
		}
		if n := f.count(t, "events", dbx.HashExp{"name": "groups.update", "modelId": g.Id}); n != 2 {
			t.Fatalf("expected two groups.update events, got %d", n)
		}
	})

	t.Run("requires authentication", func(t *testing.T) {
		f.anonymous(t, "/api/groups.update_user")
	})

	t.Run("requires admin", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		f.addMember(t, g, f.other, "")
		f.as(t, f.member).Post("/api/groups.update_user", map[string]any{"id": g.Id, "userId": f.other.Id, "permission": "admin"}).
			Expect(t, http.StatusForbidden)
	})

	t.Run("404s if user is not in group", func(t *testing.T) {
		g := f.group(t, f.team, nil)
		admin.Post("/api/groups.update_user", map[string]any{"id": g.Id, "userId": f.member.Id, "permission": "admin"}).
			Expect(t, http.StatusNotFound)
	})
}
