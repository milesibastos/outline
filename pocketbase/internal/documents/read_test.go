package documents_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app                          core.App
	team                         *core.Record
	admin, member, other, viewer *core.Record
	handler                      http.Handler

	// open is a collection every member can edit, closed a private one
	// only admin belongs to.
	open, closed *core.Record
	// stub is the sidecar, which records collaboration reloads.
	stub *content.Stub
	// jobs records the scheduled tasks.
	jobs *testutil.Jobs
}

// testFiles is the file storage configuration of the tests.
var testFiles = files.Config{SecretKey: "secret", URL: "https://outline.test", KeyPrefix: "outline", ImportMaxSize: 64 * 1024}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	jobs := &testutil.Jobs{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: jobs, Files: &testFiles}.WithDefaults(app)

	// Registered as in main.go: repo audits the pins the endpoints delete.
	repo.RegisterHooks(app, deps.Events)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited, fileoperations.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	fileoperations.Register(app, deps)
	f := &fixture{app: app, stub: stub, jobs: jobs}
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.other = testutil.User(t, app, f.team, "other@acme.test", "member")
	f.viewer = testutil.User(t, app, f.team, "viewer@acme.test", "viewer")
	f.handler = testutil.Handler(t, app)

	admin := f.as(t, f.admin)
	open := admin.Post("/api/collections.create", map[string]any{"name": "Open", "permission": "read_write"}).Expect(t, http.StatusOK).Data()
	closed := admin.Post("/api/collections.create", map[string]any{"name": "Closed"}).Expect(t, http.StatusOK).Data()
	f.open = f.find(t, "collections", open["id"].(string))
	f.closed = f.find(t, "collections", closed["id"].(string))
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

func (f *fixture) find(t *testing.T, collection, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

var urlIDs = 0

// doc creates a published document in c by user, with extra columns.
func (f *fixture) doc(t *testing.T, c, user *core.Record, title string, extra map[string]any) *core.Record {
	t.Helper()
	urlIDs++
	data := map[string]any{
		"title":            title,
		"urlId":            fmt.Sprintf("doc%07d", urlIDs),
		"teamId":           f.team.Id,
		"createdById":      user.Id,
		"lastModifiedById": user.Id,
		"publishedAt":      types.NowDateTime(),
		"content":          content.EmptyDoc,
	}
	if c != nil {
		data["outlineCollectionId"] = c.Id
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "documents", data)
}

// setStructure stores the collection's documentStructure, top-level ids
// only, in order.
func (f *fixture) setStructure(t *testing.T, c *core.Record, docs ...*core.Record) {
	t.Helper()
	nodes := make([]map[string]any, len(docs))
	for i, d := range docs {
		nodes[i] = map[string]any{"id": d.Id, "title": d.GetString("title"), "url": "/doc/x-" + d.GetString("urlId"), "children": []any{}}
	}
	c.Set("documentStructure", nodes)
	if err := f.app.Save(c); err != nil {
		t.Fatal(err)
	}
}

func withField(r *core.Record, field string, value any) *core.Record {
	r.Set(field, value)
	return r
}

func titles(items []map[string]any) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i], _ = it["title"].(string)
	}
	return out
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

func TestList(t *testing.T) {
	f := setup(t)
	now := types.NowDateTime()
	a := f.doc(t, f.open, f.admin, "Alpha", nil)
	b := f.doc(t, f.open, f.member, "Beta", nil)
	f.doc(t, f.open, f.member, "Member draft", map[string]any{"publishedAt": ""})
	f.doc(t, f.open, f.other, "Other draft", map[string]any{"publishedAt": ""})
	f.doc(t, f.open, f.admin, "Archived", map[string]any{"archivedAt": now})
	f.doc(t, f.open, f.admin, "Deleted", map[string]any{"deletedAt": now, "deletedById": f.admin.Id})
	f.doc(t, f.open, f.admin, "Template", map[string]any{"template": true})
	f.doc(t, f.closed, f.admin, "Secret", nil)

	member := f.as(t, f.member)
	res := member.Post("/api/documents.list", map[string]any{}).Expect(t, http.StatusOK)
	if got := sorted(titles(res.List())); !slices.Equal(got, []string{"Alpha", "Beta"}) {
		t.Fatalf("list returned %v", got)
	}
	if total := res.JSON["pagination"].(map[string]any)["total"]; total != float64(2) {
		t.Fatalf("expected a total of 2, got %v", total)
	}
	if policies := res.JSON["policies"].([]any); len(policies) != 2 {
		t.Fatalf("expected a policy per document, got %v", policies)
	}

	// The admin also reads the private collection.
	got := titles(f.as(t, f.admin).Post("/api/documents.list", map[string]any{}).Expect(t, http.StatusOK).List())
	if !slices.Contains(got, "Secret") {
		t.Fatalf("admin list returned %v", got)
	}

	// Drafts are listed only to their creator.
	got = titles(member.Post("/api/documents.list", map[string]any{"statusFilter": []string{"draft"}}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Member draft"}) {
		t.Fatalf("draft list returned %v", got)
	}
	got = titles(member.Post("/api/documents.list", map[string]any{"statusFilter": []string{"archived"}}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Archived"}) {
		t.Fatalf("archived list returned %v", got)
	}

	// Sorted by title, both ways, and by the collection's structure.
	got = titles(member.Post("/api/documents.list", map[string]any{"sort": "title", "direction": "ASC"}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Alpha", "Beta"}) {
		t.Fatalf("title ASC returned %v", got)
	}
	f.setStructure(t, f.open, b, a)
	got = titles(member.Post("/api/documents.list", map[string]any{"collectionId": f.open.Id, "sort": "index", "direction": "ASC"}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Beta", "Alpha"}) {
		t.Fatalf("index sort returned %v", got)
	}

	// The filter DSL, and its collection authorization.
	filters := []map[string]any{{"field": "createdById", "operator": "eq", "value": f.member.Id}}
	got = titles(member.Post("/api/documents.list", map[string]any{"filters": filters}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Beta"}) {
		t.Fatalf("createdById filter returned %v", got)
	}

	// userId matches collaborators, and ownerIds document owners.
	if err := f.app.Save(withField(a, "collaboratorIds", []string{f.member.Id, f.other.Id})); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Save(withField(b, "ownerIds", []string{f.other.Id})); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{"userId": "Alpha", "ownerIds": "Beta"} {
		filters = []map[string]any{{"field": field, "operator": "in", "value": []string{f.other.Id, f.viewer.Id}}}
		got = titles(member.Post("/api/documents.list", map[string]any{"filters": filters}).Expect(t, http.StatusOK).List())
		if !slices.Equal(got, []string{want}) {
			t.Fatalf("%s filter returned %v", field, got)
		}
	}

	filters = []map[string]any{{"field": "collectionId", "operator": "eq", "value": f.closed.Id}}
	member.Post("/api/documents.list", map[string]any{"filters": filters}).Expect(t, http.StatusForbidden)
	member.Post("/api/documents.list", map[string]any{"filters": filters, "userId": f.member.Id}).Expect(t, http.StatusBadRequest)
	member.Post("/api/documents.list", map[string]any{"sort": "nope"}).Expect(t, http.StatusBadRequest)

	// With x-client-version, the total is offset + rows, one past the page.
	member.Header.Set("x-client-version", "1")
	res = member.Post("/api/documents.list", map[string]any{"limit": 1}).Expect(t, http.StatusOK)
	if len(res.List()) != 1 || res.JSON["pagination"].(map[string]any)["total"] != float64(2) {
		t.Fatalf("unexpected client page %v", res.JSON)
	}
}

func TestArchivedDeletedDrafts(t *testing.T) {
	f := setup(t)
	now := types.NowDateTime()
	f.doc(t, f.open, f.admin, "Alpha", nil)
	f.doc(t, f.open, f.member, "Member draft", map[string]any{"publishedAt": ""})
	f.doc(t, f.open, f.other, "Other draft", map[string]any{"publishedAt": ""})
	f.doc(t, f.open, f.admin, "Archived", map[string]any{"archivedAt": now})
	f.doc(t, f.open, f.admin, "Deleted", map[string]any{"deletedAt": now, "deletedById": f.admin.Id})
	f.doc(t, f.open, f.other, "Deleted draft", map[string]any{"publishedAt": "", "deletedAt": now, "deletedById": f.other.Id})

	member := f.as(t, f.member)
	got := titles(member.Post("/api/documents.archived", map[string]any{}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Archived"}) {
		t.Fatalf("archived returned %v", got)
	}
	member.Post("/api/documents.archived", map[string]any{"sort": "index"}).Expect(t, http.StatusBadRequest)

	// Another user's deleted draft stays hidden.
	got = titles(member.Post("/api/documents.deleted", map[string]any{}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Deleted"}) {
		t.Fatalf("deleted returned %v", got)
	}
	f.as(t, f.viewer).Post("/api/documents.deleted", map[string]any{}).Expect(t, http.StatusForbidden)

	got = titles(member.Post("/api/documents.drafts", map[string]any{}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Member draft"}) {
		t.Fatalf("drafts returned %v", got)
	}
	got = titles(member.Post("/api/documents.drafts", map[string]any{"dateFilter": "day", "collectionId": f.open.Id}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Member draft"}) {
		t.Fatalf("drafts of the day returned %v", got)
	}
	member.Post("/api/documents.drafts", map[string]any{"collectionId": f.closed.Id}).Expect(t, http.StatusForbidden)
}

func TestInfo(t *testing.T) {
	f := setup(t)
	a := f.doc(t, f.open, f.admin, "Alpha", nil)
	secret := f.doc(t, f.closed, f.admin, "Secret", nil)
	deleted := f.doc(t, f.open, f.member, "Deleted", map[string]any{"deletedAt": types.NowDateTime(), "deletedById": f.member.Id})

	member := f.as(t, f.member)
	for _, id := range []string{a.Id, "alpha-" + a.GetString("urlId")} {
		data := member.Post("/api/documents.info", map[string]any{"id": id}).Expect(t, http.StatusOK).Data()
		if data["id"] != a.Id || data["title"] != "Alpha" {
			t.Fatalf("info(%s) returned %v", id, data)
		}
	}

	// API version 2 wraps the document.
	data := member.Post("/api/documents.info", map[string]any{"id": a.Id, "apiVersion": 2}).Expect(t, http.StatusOK).Data()
	if doc, ok := data["document"].(map[string]any); !ok || doc["id"] != a.Id {
		t.Fatalf("expected a wrapped document, got %v", data)
	}

	member.Post("/api/documents.info", map[string]any{"id": secret.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/documents.info", map[string]any{"id": "00000000-0000-4000-8000-000000000000"}).Expect(t, http.StatusNotFound)
	member.Post("/api/documents.info", map[string]any{}).Expect(t, http.StatusBadRequest)
	if res := member.Post("/api/documents.info", map[string]any{"id": nil}).Expect(t, http.StatusBadRequest); res.JSON["message"] != "id: Must be a valid UUID or slug" {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}

	// A deleted document is sent to who can restore it.
	member.Post("/api/documents.info", map[string]any{"id": deleted.Id}).Expect(t, http.StatusOK)
	f.as(t, f.viewer).Post("/api/documents.info", map[string]any{"id": deleted.Id}).Expect(t, http.StatusForbidden)
}

func TestViewedAndTree(t *testing.T) {
	f := setup(t)
	a := f.doc(t, f.open, f.admin, "Alpha", nil)
	b := f.doc(t, f.open, f.admin, "Beta", nil)
	secret := f.doc(t, f.closed, f.admin, "Secret", nil)
	for _, d := range []*core.Record{a, secret} {
		testutil.Save(t, f.app, "views", map[string]any{"documentId": d.Id, "userId": f.member.Id, "count": 1})
	}

	member := f.as(t, f.member)
	got := titles(member.Post("/api/documents.viewed", map[string]any{}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Alpha"}) {
		t.Fatalf("viewed returned %v", got)
	}

	f.setStructure(t, f.open, a, b)
	tree := member.Post("/api/documents.documents", map[string]any{"id": b.Id}).Expect(t, http.StatusOK).Data()
	if tree["id"] != b.Id || tree["title"] != "Beta" {
		t.Fatalf("documents returned %v", tree)
	}
}

func TestMembershipsAndUsers(t *testing.T) {
	f := setup(t)
	a := f.doc(t, f.closed, f.admin, "Secret", nil)
	testutil.Save(t, f.app, "user_permissions", map[string]any{"documentId": a.Id, "userId": f.member.Id, "permission": "read", "createdById": f.admin.Id})
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Writers", "teamId": f.team.Id, "createdById": f.admin.Id})
	testutil.Save(t, f.app, "group_permissions", map[string]any{"documentId": a.Id, "groupId": group.Id, "permission": "read_write", "createdById": f.admin.Id})

	// Members of a document read it, but listing members needs update.
	member := f.as(t, f.member)
	member.Post("/api/documents.info", map[string]any{"id": a.Id}).Expect(t, http.StatusOK)
	member.Post("/api/documents.memberships", map[string]any{"id": a.Id}).Expect(t, http.StatusForbidden)

	admin := f.as(t, f.admin)
	data := admin.Post("/api/documents.memberships", map[string]any{"id": a.Id}).Expect(t, http.StatusOK).Data()
	if users := data["users"].([]any); len(users) != 1 || users[0].(map[string]any)["id"] != f.member.Id {
		t.Fatalf("memberships returned %v", data)
	}
	data = admin.Post("/api/documents.memberships", map[string]any{"id": a.Id, "permission": "read_write"}).Expect(t, http.StatusOK).Data()
	if len(data["memberships"].([]any)) != 0 {
		t.Fatalf("permission filter returned %v", data)
	}
	data = admin.Post("/api/documents.group_memberships", map[string]any{"id": a.Id, "query": "writ"}).Expect(t, http.StatusOK).Data()
	if groups := data["groups"].([]any); len(groups) != 1 || groups[0].(map[string]any)["id"] != group.Id {
		t.Fatalf("group_memberships returned %v", data)
	}

	// DocumentsMembershipsSchema's permission is .optional(), so null is
	// refused.
	for _, route := range []string{"documents.memberships", "documents.group_memberships"} {
		admin.Post("/api/"+route, map[string]any{"id": a.Id, "permission": nil}).
			ExpectError(t, http.StatusBadRequest, `permission: Invalid option: expected one of "read"|"read_write"|"admin"`)
	}

	// documents.users lists the document's and the collection's members.
	res := admin.Post("/api/documents.users", map[string]any{"id": a.Id}).Expect(t, http.StatusOK)
	ids := make([]string, 0)
	for _, u := range res.List() {
		ids = append(ids, u["id"].(string))
	}
	if !slices.Equal(sorted(ids), sorted([]string{f.admin.Id, f.member.Id})) {
		t.Fatalf("users returned %v", ids)
	}
}

func TestListIndexAndFilterCase(t *testing.T) {
	f := setup(t)
	a := f.doc(t, f.open, f.admin, "Alpha", nil)
	b := f.doc(t, f.open, f.member, "Beta", nil)
	c := f.doc(t, f.open, f.member, "Gamma", nil)
	f.setStructure(t, f.open, c, b, a)
	member := f.as(t, f.member)

	// A counted page sorted by index keeps the first documents of the
	// structure, not whichever the database returns first.
	got := titles(member.Post("/api/documents.list", map[string]any{"collectionId": f.open.Id, "sort": "index", "direction": "ASC", "limit": 2}).Expect(t, http.StatusOK).List())
	if !slices.Equal(got, []string{"Gamma", "Beta"}) {
		t.Fatalf("index page returned %v", got)
	}

	// Without a collection there is no structure to sort by.
	got = titles(member.Post("/api/documents.list", map[string]any{"sort": "index"}).Expect(t, http.StatusOK).List())
	if !slices.Equal(sorted(got), []string{"Alpha", "Beta", "Gamma"}) {
		t.Fatalf("index sort without a collection returned %v", got)
	}

	// Filter uuids match in any letter case, as in Postgres.
	// Saving a document makes its creator a collaborator, so the filter
	// looks for another user.
	if err := f.app.Save(withField(a, "collaboratorIds", []string{f.other.Id})); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string][]string{"collectionId": {"Alpha", "Beta", "Gamma"}, "userId": {"Alpha"}} {
		value := f.open.Id
		if field == "userId" {
			value = f.other.Id
		}
		filters := []map[string]any{{"field": field, "operator": "eq", "value": strings.ToUpper(value)}}
		got = titles(member.Post("/api/documents.list", map[string]any{"filters": filters}).Expect(t, http.StatusOK).List())
		if !slices.Equal(sorted(got), want) {
			t.Fatalf("uppercase %s filter returned %v", field, got)
		}
	}
}

func TestUsersAndTrialImports(t *testing.T) {
	f := setup(t)
	a := f.doc(t, f.open, f.admin, "Alpha", nil)
	f.member.Set("name", "mem_ber")
	if err := f.app.Save(f.member); err != nil {
		t.Fatal(err)
	}
	f.other.Set("deletedAt", types.NowDateTime())
	if err := f.app.Save(f.other); err != nil {
		t.Fatal(err)
	}

	// Deleted users are left out, and the query matches % and _ literally.
	admin := f.as(t, f.admin)
	for _, u := range admin.Post("/api/documents.users", map[string]any{"id": a.Id}).Expect(t, http.StatusOK).List() {
		if u["id"] == f.other.Id {
			t.Fatalf("documents.users listed a deleted user")
		}
	}
	res := admin.Post("/api/documents.users", map[string]any{"id": a.Id, "query": "m_b"}).Expect(t, http.StatusOK)
	if users := res.List(); len(users) != 1 || users[0]["id"] != f.member.Id {
		t.Fatalf("query m_b returned %v", users)
	}

	// A document imported during a trial needs a paid plan.
	trial := f.doc(t, f.open, f.admin, "Trial", map[string]any{"importId": "00000000-0000-4000-8000-000000000001", "sourceMetadata": map[string]any{"trial": true}})
	admin.Post("/api/documents.info", map[string]any{"id": trial.Id}).Expect(t, http.StatusPaymentRequired)
}

// Since upstream #14882, Document.withAccess hides other users' drafts from
// every listing that includes drafts, so an archived draft no longer shows
// through the archived shape of statusFilter.
func TestListHidesOtherUsersArchivedDrafts(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.other, "Archived draft", map[string]any{"publishedAt": "", "archivedAt": types.NowDateTime()})
	body := map[string]any{"statusFilter": []string{"draft", "archived"}}
	expectList(t, f.list(t, f.member, body))
	expectList(t, f.list(t, f.other, body), d.Id)
}
