package collections_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type published struct {
	mu     sync.Mutex
	events []string
}

func (p *published) Publish(_ core.App, e events.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, e.Name)
	return nil
}

func (p *published) has(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(p.events, name)
}

type fixture struct {
	app                          core.App
	collab                       *content.Stub
	jobs                         *testutil.Jobs
	published                    *published
	team                         *core.Record
	admin, member, other, viewer *core.Record
	handler                      http.Handler
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, collab: &content.Stub{}, jobs: &testutil.Jobs{}, published: &published{}}
	deps := service.Deps{Content: f.collab, Collab: f.collab, Jobs: f.jobs, Events: f.published}
	events.Register(app, deps.Events, slices.Concat(collections.Audited, fileoperations.Audited)...)
	collections.Register(app, deps)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.other = testutil.User(t, app, f.team, "other@acme.test", "member")
	f.viewer = testutil.User(t, app, f.team, "viewer@acme.test", "viewer")
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	c := testutil.NewClient(t, f.app, f.handler, user)
	c.Header.Set("x-api-version", "3")
	return c
}

func (f *fixture) create(t *testing.T, c *testutil.Client, body map[string]any) map[string]any {
	t.Helper()
	return c.Post("/api/collections.create", body).Expect(t, http.StatusOK).Data()
}

func names(items []map[string]any) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i], _ = it["name"].(string)
	}
	slices.Sort(out)
	return out
}

func TestCreateAndInfo(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	res := member.Post("/api/collections.create", map[string]any{"name": "Engineering", "description": "Hello"}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["name"] != "Engineering" || data["permission"] != nil || data["sharing"] != true {
		t.Fatalf("unexpected collection %v", data)
	}
	if data["index"] == "" || data["urlId"] == "" || data["url"] == "" {
		t.Fatalf("expected index, urlId and url, got %v", data)
	}

	// "should create collection": sorted by index unless asked otherwise.
	if sort, _ := data["sort"].(map[string]any); sort["field"] != "index" || sort["direction"] != "asc" {
		t.Fatalf("sort = %v, want index asc", data["sort"])
	}
	if _, ok := data["data"].(map[string]any); !ok {
		t.Fatalf("expected ProseMirror data for API version 3, got %v", data["data"])
	}
	policies := res.JSON["policies"].([]any)
	abilities := policies[0].(map[string]any)["abilities"].(map[string]any)
	if abilities["update"] == false || abilities["delete"] == false {
		t.Fatalf("the creator should manage the collection: %v", abilities)
	}

	// The creator holds the manage permission, without an add_user event.
	m := &core.Record{}
	if err := f.app.RecordQuery("user_permissions").AndWhere(dbx.HashExp{"outlineCollectionId": data["id"], "userId": f.member.Id}).One(m); err != nil {
		t.Fatal(err)
	}
	if m.GetString("permission") != "admin" {
		t.Fatalf("expected admin membership, got %q", m.GetString("permission"))
	}
	if !f.published.has("collections.create") || f.published.has("collections.add_user") {
		t.Fatalf("unexpected events %v", f.published.events)
	}

	// Found by uuid and by url slug.
	for _, id := range []string{data["id"].(string), "engineering-" + data["urlId"].(string)} {
		got := member.Post("/api/collections.info", map[string]any{"id": id}).Expect(t, http.StatusOK).Data()
		if got["id"] != data["id"] {
			t.Fatalf("info(%s) returned %v", id, got["id"])
		}
	}
	member.Post("/api/collections.info", map[string]any{"id": "00000000-0000-4000-8000-000000000000"}).Expect(t, http.StatusNotFound)
	member.Post("/api/collections.info", map[string]any{}).Expect(t, http.StatusBadRequest)

	// Without the x-api-version header, the description is markdown.
	member.Header.Del("x-api-version")
	got := member.Post("/api/collections.info", map[string]any{"id": data["id"]}).Expect(t, http.StatusOK).Data()
	if got["description"] != "Hello" {
		t.Fatalf("expected markdown description, got %v", got["description"])
	}

	// Viewers cannot create collections.
	f.as(t, f.viewer).Post("/api/collections.create", map[string]any{"name": "Nope"}).Expect(t, http.StatusForbidden)
}

func TestPrivateCollectionsAreHidden(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	other := f.as(t, f.other)
	f.create(t, member, map[string]any{"name": "Open", "permission": "read_write"})
	private := f.create(t, member, map[string]any{"name": "Private"})

	if got := names(other.Post("/api/collections.list", nil).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Open"}) {
		t.Fatalf("other member listed %v", got)
	}
	other.Post("/api/collections.info", map[string]any{"id": private["id"]}).Expect(t, http.StatusForbidden)

	// Adding the user to the private collection shows it.
	member.Post("/api/collections.add_user", map[string]any{"id": private["id"], "userId": f.other.Id}).Expect(t, http.StatusOK)
	if got := names(other.Post("/api/collections.list", nil).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Open", "Private"}) {
		t.Fatalf("after add_user other listed %v", got)
	}
	if !f.published.has("collections.add_user") {
		t.Fatalf("expected collections.add_user, got %v", f.published.events)
	}

	memberships := member.Post("/api/collections.memberships", map[string]any{"id": private["id"]}).Expect(t, http.StatusOK)
	if n := len(memberships.Data()["memberships"].([]any)); n != 2 {
		t.Fatalf("expected 2 memberships, got %d", n)
	}

	member.Post("/api/collections.remove_user", map[string]any{"id": private["id"], "userId": f.other.Id}).Expect(t, http.StatusOK)
	other.Post("/api/collections.info", map[string]any{"id": private["id"]}).Expect(t, http.StatusForbidden)
	if len(f.collab.Disconnected) == 0 {
		t.Fatal("expected the removed user to be disconnected from collaboration")
	}

	// The last manager cannot be removed.
	res := member.Post("/api/collections.remove_user", map[string]any{"id": private["id"], "userId": f.member.Id}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "At least one user or group must have manage permissions" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
}

func TestListFilters(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	f.create(t, member, map[string]any{"name": "Alpha", "permission": "read"})
	f.create(t, member, map[string]any{"name": "Beta", "permission": "read_write"})
	f.create(t, member, map[string]any{"name": "Gamma"})

	list := func(body map[string]any) []string {
		t.Helper()
		return names(member.Post("/api/collections.list", body).Expect(t, http.StatusOK).List())
	}
	cases := []struct {
		filters []any
		want    []string
	}{
		{[]any{map[string]any{"field": "permission", "operator": "isNull"}}, []string{"Gamma"}},
		{[]any{map[string]any{"field": "permission", "operator": "neq", "value": "read"}}, []string{"Beta"}},
		{[]any{map[string]any{"field": "permission", "operator": "in", "value": []string{"read", "read_write"}}}, []string{"Alpha", "Beta"}},
		{[]any{map[string]any{"field": "name", "operator": "contains", "value": "AMM"}}, []string{"Gamma"}},
		{[]any{map[string]any{"field": "name", "operator": "startsWithStrict", "value": "al"}}, nil},
		{[]any{map[string]any{"field": "name", "operator": "endsWith", "value": "TA"}}, []string{"Beta"}},
		{[]any{map[string]any{"operator": "OR", "filters": []any{
			map[string]any{"field": "name", "operator": "eq", "value": "Alpha"},
			map[string]any{"field": "permission", "operator": "isNull"},
		}}}, []string{"Alpha", "Gamma"}},
		{[]any{map[string]any{"field": "createdAt", "operator": "gte", "value": "-P1D"}}, []string{"Alpha", "Beta", "Gamma"}},
		{[]any{map[string]any{"field": "createdAt", "operator": "lt", "value": "2000-01-01"}}, nil},
	}
	for _, c := range cases {
		if got := list(map[string]any{"filters": c.filters}); !slices.Equal(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("filters %v: got %v, want %v", c.filters, got, c.want)
		}
	}
	if got := list(map[string]any{"query": "bet"}); !slices.Equal(got, []string{"Beta"}) {
		t.Errorf("query: got %v", got)
	}

	for _, bad := range []map[string]any{
		{"filters": []any{map[string]any{"field": "permission", "operator": "contains", "value": "r"}}},
		{"filters": []any{map[string]any{"field": "permission", "operator": "eq", "value": "nope"}}},
		{"filters": []any{map[string]any{"field": "secret", "operator": "eq", "value": "x"}}},
		{"filters": []any{map[string]any{"field": "name", "operator": "isNull", "value": "x"}}},
		{"filters": []any{}},
		{"filters": []any{map[string]any{"field": "name", "operator": "eq", "value": "x"}}, "query": "x"},
	} {
		member.Post("/api/collections.list", bad).Expect(t, http.StatusBadRequest)
	}
}

func TestUpdateArchiveRestoreDelete(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	first := f.create(t, member, map[string]any{"name": "First", "permission": "read_write"})
	second := f.create(t, member, map[string]any{"name": "Second", "permission": "read_write"})

	updated := member.Post("/api/collections.update", map[string]any{"id": second["id"], "name": "Renamed", "permission": "read"}).Expect(t, http.StatusOK).Data()
	if updated["name"] != "Renamed" || updated["permission"] != "read" {
		t.Fatalf("unexpected update %v", updated)
	}
	if !f.published.has("collections.update") || !f.published.has("collections.permission_changed") {
		t.Fatalf("expected update and permission_changed events, got %v", f.published.events)
	}
	f.as(t, f.other).Post("/api/collections.update", map[string]any{"id": second["id"], "name": "Hijack"}).Expect(t, http.StatusForbidden)

	archived := member.Post("/api/collections.archive", map[string]any{"id": second["id"]}).Expect(t, http.StatusOK).Data()
	if archived["archivedAt"] == nil {
		t.Fatalf("expected archivedAt, got %v", archived)
	}
	if got := names(member.Post("/api/collections.list", nil).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"First"}) {
		t.Fatalf("archived collection listed: %v", got)
	}
	archivedList := member.Post("/api/collections.list", map[string]any{"statusFilter": []string{"archived"}}).Expect(t, http.StatusOK).List()
	if got := names(archivedList); !slices.Equal(got, []string{"Renamed"}) {
		t.Fatalf("archived filter listed %v", got)
	}
	member.Post("/api/collections.restore", map[string]any{"id": second["id"]}).Expect(t, http.StatusOK)

	doc := testutil.Save(t, f.app, "documents", map[string]any{
		"title": "Doc", "urlId": "docdocdoc1", "teamId": f.team.Id, "outlineCollectionId": second["id"],
		"createdById": f.member.Id, "lastModifiedById": f.member.Id, "publishedAt": "2024-01-01 00:00:00.000Z",
	})

	// Drafts are neither archived nor deleted with their collection, as
	// Document.update keeps to the default scope:
	// DetachDraftsFromCollectionTask moves them out of it instead.
	draft := testutil.Save(t, f.app, "documents", map[string]any{
		"title": "Draft", "urlId": "draftdraf1", "teamId": f.team.Id, "outlineCollectionId": second["id"],
		"createdById": f.member.Id, "lastModifiedById": f.member.Id,
	})
	member.Post("/api/collections.archive", map[string]any{"id": second["id"]}).Expect(t, http.StatusOK)
	if got, _ := f.app.FindRecordById("documents", draft.Id); got.GetString("archivedAt") != "" {
		t.Fatal("expected the draft not to be archived with its collection")
	}
	member.Post("/api/collections.restore", map[string]any{"id": second["id"]}).Expect(t, http.StatusOK)

	member.Post("/api/collections.delete", map[string]any{"id": second["id"]}).Expect(t, http.StatusOK)
	doc, _ = f.app.FindRecordById("documents", doc.Id)
	if doc.GetDateTime("deletedAt").IsZero() {
		t.Fatal("expected the collection's documents to be deleted")
	}
	if got, _ := f.app.FindRecordById("documents", draft.Id); got.GetString("deletedAt") != "" {
		t.Fatal("expected the draft not to be deleted with its collection")
	}
	if !f.published.has("collections.delete") {
		t.Fatalf("expected collections.delete, got %v", f.published.events)
	}

	res := member.Post("/api/collections.delete", map[string]any{"id": first["id"]}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "Cannot delete last collection" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
}

// TestListIndexesCollections mirrors collectionIndexing's tests
// (server/utils/indexing.test.ts): collections.list gives the collections
// without an index one and stores it, and keeps the existing indexes.
func TestListIndexesCollections(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	first := f.create(t, member, map[string]any{"name": "First", "permission": "read_write"})
	second := f.create(t, member, map[string]any{"name": "Second", "permission": "read_write"})
	kept := f.create(t, member, map[string]any{"name": "Third", "permission": "read_write"})
	for id, index := range map[any]string{first["id"]: "", second["id"]: "", kept["id"]: "a1"} {
		if _, err := f.app.DB().Update("collections", dbx.Params{"index": index}, dbx.HashExp{"id": id}).Execute(); err != nil {
			t.Fatal(err)
		}
	}

	indexes := map[any]string{}
	for _, c := range member.Post("/api/collections.list", nil).Expect(t, http.StatusOK).List() {
		indexes[c["id"]], _ = c["index"].(string)
	}
	if indexes[first["id"]] == "" || indexes[second["id"]] == "" {
		t.Fatalf("expected indexes for the collections without one, got %v", indexes)
	}
	if indexes[kept["id"]] != "a1" {
		t.Fatalf("expected the existing index to be kept, got %v", indexes)
	}
	for _, c := range []map[string]any{first, second} {
		stored, err := f.app.FindRecordById("collections", c["id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if stored.GetString("index") != indexes[c["id"]] {
			t.Fatalf("expected the index to be stored, got %q for %v", stored.GetString("index"), c["name"])
		}
	}
}

func TestMoveAndGroups(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	a := f.create(t, member, map[string]any{"name": "A"})
	b := f.create(t, member, map[string]any{"name": "B"})

	// Only admins reorder the sidebar.
	member.Post("/api/collections.move", map[string]any{"id": a["id"], "index": b["index"]}).Expect(t, http.StatusForbidden)
	moved := f.as(t, f.admin).Post("/api/collections.move", map[string]any{"id": a["id"], "index": b["index"]}).Expect(t, http.StatusOK)
	if moved.Data()["index"] == b["index"] || moved.Data()["index"] == "" {
		t.Fatalf("expected a new index after the collision, got %v", moved.Data())
	}

	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Team", "teamId": f.team.Id, "createdById": f.admin.Id})
	testutil.Save(t, f.app, "group_users", map[string]any{"groupId": group.Id, "userId": f.other.Id, "createdById": f.admin.Id})
	member.Post("/api/collections.add_group", map[string]any{"id": b["id"], "groupId": group.Id, "permission": "read"}).Expect(t, http.StatusOK)
	f.as(t, f.other).Post("/api/collections.info", map[string]any{"id": b["id"]}).Expect(t, http.StatusOK)
	groups := member.Post("/api/collections.group_memberships", map[string]any{"id": b["id"]}).Expect(t, http.StatusOK).Data()
	if n := len(groups["groupMemberships"].([]any)); n != 1 {
		t.Fatalf("expected 1 group membership, got %d", n)
	}
	member.Post("/api/collections.remove_group", map[string]any{"id": b["id"], "groupId": group.Id}).Expect(t, http.StatusOK)
	f.as(t, f.other).Post("/api/collections.info", map[string]any{"id": b["id"]}).Expect(t, http.StatusForbidden)

	// The sidecar knows no groups, so the group's members are disconnected.
	if last := f.collab.Disconnected[len(f.collab.Disconnected)-1]; !slices.Equal(last.UserIDs, []string{f.other.Id}) {
		t.Fatalf("expected the group's members to be disconnected, got %+v", last)
	}

	// Membership events belong to their collection.
	ev := &core.Record{}
	if err := f.app.RecordQuery("events").AndWhere(dbx.HashExp{"name": "collections.add_group"}).One(ev); err != nil {
		t.Fatal(err)
	}
	if ev.GetString("outlineCollectionId") != b["id"] {
		t.Fatalf("expected the event on collection %v, got %q", b["id"], ev.GetString("outlineCollectionId"))
	}

	// As GroupMembership.modelId, a group membership's event is about the
	// group, which the live updates and collaboration processors read.
	if ev.GetString("modelId") != group.Id {
		t.Fatalf("expected the event's modelId to be group %s, got %q", group.Id, ev.GetString("modelId"))
	}
	if !f.published.has("collections.add_group") || !f.published.has("collections.remove_group") {
		t.Fatalf("expected group events, got %v", f.published.events)
	}
}

func TestExport(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)
	c := f.create(t, admin, map[string]any{"name": "Docs"})
	op := admin.Post("/api/collections.export", map[string]any{"id": c["id"], "format": "outline-markdown"}).Expect(t, http.StatusOK).Data()
	if op["fileOperation"] == nil {
		t.Fatalf("expected a file operation, got %v", op)
	}
	admin.Post("/api/collections.export_all", map[string]any{}).Expect(t, http.StatusOK)

	// The exports run when their fileOperations.create event is processed.
	if n, _ := f.app.CountRecords("file_operations"); n != 2 || !f.published.has("fileOperations.create") {
		t.Fatalf("expected 2 file operations and their events, got %d and %v", n, f.published.events)
	}
	f.as(t, f.member).Post("/api/collections.export_all", map[string]any{}).Expect(t, http.StatusForbidden)
}

func TestLastGroupManager(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	c := f.create(t, member, map[string]any{"name": "Managed"})
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Managers", "teamId": f.team.Id, "createdById": f.admin.Id})
	testutil.Save(t, f.app, "group_users", map[string]any{"groupId": group.Id, "userId": f.member.Id, "createdById": f.admin.Id})
	member.Post("/api/collections.add_group", map[string]any{"id": c["id"], "groupId": group.Id, "permission": "admin"}).Expect(t, http.StatusOK)

	// With a group managing it, the last user manager can leave.
	member.Post("/api/collections.remove_user", map[string]any{"id": c["id"], "userId": f.member.Id}).Expect(t, http.StatusOK)

	// The group is now the last manager, so it can be neither downgraded
	// nor removed.
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/api/collections.add_group", map[string]any{"id": c["id"], "groupId": group.Id, "permission": "read"}},
		{"/api/collections.remove_group", map[string]any{"id": c["id"], "groupId": group.Id}},
	} {
		res := member.Post(call.path, call.body).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "At least one user or group must have manage permissions" {
			t.Fatalf("%s: unexpected error %v", call.path, res.JSON)
		}
	}
}

func TestDeletedMembers(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	c := f.create(t, member, map[string]any{"name": "Private"})

	// A deleted user can be neither a member nor an owner.
	f.other.Set("deletedAt", "2024-01-01 00:00:00.000Z")
	if err := f.app.Save(f.other); err != nil {
		t.Fatal(err)
	}
	member.Post("/api/collections.add_user", map[string]any{"id": c["id"], "userId": f.other.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/collections.update", map[string]any{"id": c["id"], "ownerIds": []string{f.other.Id}}).Expect(t, http.StatusBadRequest)

	// A deleted group membership grants nothing: it is not listed, not
	// removed and does not count as a manager.
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Gone", "teamId": f.team.Id, "createdById": f.admin.Id})
	testutil.Save(t, f.app, "group_permissions", map[string]any{
		"outlineCollectionId": c["id"], "groupId": group.Id, "permission": "admin",
		"createdById": f.member.Id, "deletedAt": "2024-01-01 00:00:00.000Z",
	})
	groups := member.Post("/api/collections.group_memberships", map[string]any{"id": c["id"]}).Expect(t, http.StatusOK).Data()
	if n := len(groups["groupMemberships"].([]any)); n != 0 {
		t.Fatalf("expected no group memberships, got %d", n)
	}
	member.Post("/api/collections.remove_group", map[string]any{"id": c["id"], "groupId": group.Id}).Expect(t, http.StatusBadRequest)
	member.Post("/api/collections.remove_user", map[string]any{"id": c["id"], "userId": f.member.Id}).Expect(t, http.StatusBadRequest)
}

func TestMembershipQueryMatchesLikeCharacters(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	c := f.create(t, member, map[string]any{"name": "Search"})
	f.other.Set("name", "John_Doe 100%")
	if err := f.app.Save(f.other); err != nil {
		t.Fatal(err)
	}
	member.Post("/api/collections.add_user", map[string]any{"id": c["id"], "userId": f.other.Id}).Expect(t, http.StatusOK)
	for _, query := range []string{"john_", "100%", "OHN"} {
		res := member.Post("/api/collections.memberships", map[string]any{"id": c["id"], "query": query}).Expect(t, http.StatusOK)
		if n := len(res.Data()["memberships"].([]any)); n != 1 {
			t.Errorf("query %q: expected 1 membership, got %d", query, n)
		}
	}
}

func TestValidation(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	c := f.create(t, member, map[string]any{"name": "Valid", "description": "Hello"})

	for _, bad := range []struct {
		path string
		body map[string]any
	}{
		// description and data are exclusive, even when one is null.
		{"/api/collections.create", map[string]any{"name": "X", "description": nil, "data": map[string]any{"type": "doc"}}},
		{"/api/collections.update", map[string]any{"id": c["id"], "description": "Hi", "data": nil}},

		// Names are strings of at most 100 characters without a URL.
		{"/api/collections.create", map[string]any{"name": strings.Repeat("a", 101)}},
		{"/api/collections.create", map[string]any{"name": "See https://example.com"}},
		{"/api/collections.update", map[string]any{"id": c["id"], "name": nil}},
		{"/api/collections.duplicate", map[string]any{"id": c["id"], "name": nil}},
	} {
		member.Post(bad.path, bad.body).Expect(t, http.StatusBadRequest)
	}
	got := member.Post("/api/collections.info", map[string]any{"id": c["id"]}).Expect(t, http.StatusOK).Data()
	if got["name"] != "Valid" {
		t.Fatalf("the collection changed: %v", got)
	}
}

func TestExportKeyKeepsNameInOneSegment(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)
	c := f.create(t, admin, map[string]any{"name": "Q1/Q2 ../plans"})
	op := admin.Post("/api/collections.export", map[string]any{"id": c["id"]}).Expect(t, http.StatusOK).Data()["fileOperation"].(map[string]any)
	rec, err := f.app.FindRecordById("file_operations", op["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if parts := strings.Split(rec.GetString("key"), "/"); len(parts) != 4 || parts[3] != "Q1Q2 ..plans-export.markdown.zip" {
		t.Fatalf("unexpected key %q", rec.GetString("key"))
	}

	// A workspace export is named after its file.
	all := admin.Post("/api/collections.export_all", map[string]any{}).Expect(t, http.StatusOK).Data()["fileOperation"].(map[string]any)
	if all["name"] != "Acme-export.markdown.zip" {
		t.Fatalf("unexpected name %v", all["name"])
	}
}

// Ports the createExport cases of server/models/FileOperation.test.ts.
func TestFileOperationCreateExport(t *testing.T) {
	// created returns the file operation an export responded with.
	created := func(t *testing.T, f *fixture, res map[string]any) *core.Record {
		t.Helper()
		rec, err := f.app.FindRecordById("file_operations", res["fileOperation"].(map[string]any)["id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	options := func(t *testing.T, op *core.Record) map[string]any {
		t.Helper()
		var o map[string]any
		if err := op.UnmarshalJSONField("options", &o); err != nil {
			t.Fatal(err)
		}
		return o
	}

	t.Run("should create a team export with the requested options", func(t *testing.T) {
		f := setup(t)
		res := f.as(t, f.admin).Post("/api/collections.export_all", map[string]any{"includeAttachments": false, "includePrivate": false}).Expect(t, http.StatusOK).Data()
		op := created(t, f, res)
		o := options(t, op)
		if op.GetString("type") != "export" || op.GetString("state") != "creating" || op.GetString("format") != "outline-markdown" ||
			!strings.Contains(op.GetString("key"), "uploads/"+f.team.Id+"/") || op.GetString("userId") != f.admin.Id ||
			o["includeAttachments"] != false || o["includePrivate"] != false {
			t.Fatalf("unexpected export %v", op.FieldsData())
		}
	})
	t.Run("should set the collection association for a collection export", func(t *testing.T) {
		f := setup(t)
		admin := f.as(t, f.admin)
		c := f.create(t, admin, map[string]any{"name": "Docs"})
		op := created(t, f, admin.Post("/api/collections.export", map[string]any{"id": c["id"]}).Expect(t, http.StatusOK).Data())
		if o := options(t, op); op.GetString("outlineCollectionId") != c["id"] || o["includeAttachments"] != true || o["includePrivate"] != true {
			t.Fatalf("unexpected export %v", op.FieldsData())
		}
	})
}
