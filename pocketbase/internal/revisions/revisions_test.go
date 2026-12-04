package revisions_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/revisions"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// published records the events published.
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

func (p *published) names() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, e := range p.events {
		out = append(out, e.Name)
	}
	return out
}

var testFiles = files.Config{SecretKey: "secret", URL: "https://outline.test", KeyPrefix: "outline"}

type fixture struct {
	app     core.App
	handler http.Handler
	pub     *published
	team    *core.Record
	admin   *core.Record
	member  *core.Record
	viewer  *core.Record
	open    *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	pub := &published{}
	deps := service.Deps{Content: stub, Collab: stub, Events: pub, Files: &testFiles}.WithDefaults(app)
	revisions.Register(app, deps)
	f := &fixture{app: app, pub: pub}
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.viewer = testutil.User(t, app, f.team, "viewer@acme.test", "viewer")
	f.open = f.collection(t, "read_write")
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

var urlIDs = 0

func (f *fixture) collection(t *testing.T, permission string) *core.Record {
	t.Helper()
	urlIDs++
	return testutil.Save(t, f.app, "collections", map[string]any{
		"name": "Collection", "urlId": fmt.Sprintf("col%07d", urlIDs), "teamId": f.team.Id,
		"createdById": f.admin.Id, "permission": permission,
	})
}

// paragraph is a document with one paragraph of text.
func paragraph(text string) map[string]any {
	return map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}},
	}}
}

// doc creates a published document in c by user.
func (f *fixture) doc(t *testing.T, c, user *core.Record) *core.Record {
	t.Helper()
	urlIDs++
	return testutil.Save(t, f.app, "documents", map[string]any{
		"title": "Plans", "urlId": fmt.Sprintf("doc%07d", urlIDs), "teamId": f.team.Id,
		"outlineCollectionId": c.Id, "createdById": user.Id, "lastModifiedById": user.Id,
		"publishedAt": types.NowDateTime(), "content": paragraph("Hello world"),
	})
}

// revision creates a revision of doc last edited by user, as the revisions
// processor does.
func (f *fixture) revision(t *testing.T, doc, user *core.Record, collaboratorIDs []string) *core.Record {
	t.Helper()
	doc.Set("lastModifiedById", user.Id)
	ctx := reqctx.WithActor(context.Background(), reqctx.Actor{UserID: user.Id, TeamID: f.team.Id, AuthType: "api"})
	var rev *core.Record
	err := f.app.RunInTransaction(func(tx core.App) error {
		var err error
		rev, err = revisions.CreateFromDocument(ctx, tx, f.pub, doc, collaboratorIDs)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

func (f *fixture) save(t *testing.T, rec *core.Record, fields map[string]any) {
	t.Helper()
	for k, v := range fields {
		if k == "createdAt" {
			// autodate fields are only written with SetRaw.
			dt, err := types.ParseDateTime(v)
			if err != nil {
				t.Fatal(err)
			}
			rec.SetRaw(k, dt)
			continue
		}
		rec.Set(k, v)
	}
	if err := f.app.Save(rec); err != nil {
		t.Fatal(err)
	}
}

// --- revisions.info (revisions.test.ts) -------------------------------------

func TestInfoReturnsRevision(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	rev := f.revision(t, doc, f.member, nil)

	res := f.as(t, f.member).Post("/api/revisions.info", map[string]any{"id": rev.Id}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["id"] == doc.Id || data["id"] != rev.Id || data["title"] != "Plans" || data["documentId"] != doc.Id {
		t.Fatalf("unexpected revision %v", data)
	}

	// The single revision endpoint includes the full document content.
	if data["data"] == nil || data["text"] != "# Plans\n\nHello world" {
		t.Fatalf("expected content, got %v", data)
	}
	if data["sourceMetadata"].(map[string]any)["authType"] != "api" || data["createdBy"].(map[string]any)["id"] != f.member.Id {
		t.Fatalf("unexpected author %v", data)
	}
	p := res.JSON["policies"].([]any)[0].(map[string]any)
	if p["id"] != rev.Id || p["abilities"].(map[string]any)["update"] != true || p["abilities"].(map[string]any)["delete"] != false {
		t.Fatalf("unexpected policies %v", p)
	}
}

func TestInfoReturnsLatestByDocumentID(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	data := f.as(t, f.member).Post("/api/revisions.info", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusOK).Data()
	if data["id"] != revisions.LatestID(doc.Id) || data["documentId"] != doc.Id || data["title"] != "Plans" || data["data"] == nil {
		t.Fatalf("unexpected latest revision %v", data)
	}
	if data["createdAt"] != f.find(t, doc.Id).GetDateTime("updatedAt").Time().UTC().Format("2006-01-02T15:04:05.000Z") {
		t.Fatalf("expected the document's updatedAt, got %v", data["createdAt"])
	}

	// No revision was stored.
	if n := f.count(t, dbx.HashExp{"documentId": doc.Id}); n != 0 {
		t.Fatalf("expected no stored revision, got %d", n)
	}

	// Like DocumentHelper.toMarkdown, an untitled revision keeps its heading.
	f.save(t, doc, map[string]any{"title": ""})
	data = f.as(t, f.member).Post("/api/revisions.info", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusOK).Data()
	if data["text"] != "# \n\nHello world" {
		t.Fatalf("expected an empty heading, got %q", data["text"])
	}
}

func TestInfoRequiresAuthorization(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.admin)
	rev := f.revision(t, doc, f.admin, nil)

	other := testutil.Team(t, f.app, "Other")
	outsider := testutil.User(t, f.app, other, "user@other.test", "member")
	f.as(t, outsider).Post("/api/revisions.info", map[string]any{"id": rev.Id}).Expect(t, http.StatusForbidden)
	f.as(t, outsider).Post("/api/revisions.info", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusForbidden)
}

func TestInfoValidation(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	member.Post("/api/revisions.info", map[string]any{}).Expect(t, http.StatusBadRequest)
	member.Post("/api/revisions.info", map[string]any{"id": "not-a-uuid"}).Expect(t, http.StatusBadRequest)
	member.Post("/api/revisions.info", map[string]any{"id": "0b4f1c1e-0000-4000-8000-000000000001"}).Expect(t, http.StatusNotFound)
}

// --- revisions.update (revisions.test.ts) -----------------------------------

func TestUpdateNamesRevision(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	rev := f.revision(t, doc, f.member, nil)
	member := f.as(t, f.member)

	data := member.Post("/api/revisions.update", map[string]any{"id": rev.Id, "name": "new name"}).Expect(t, http.StatusOK).Data()
	if data["name"] != "new name" {
		t.Fatalf("unexpected name %v", data["name"])
	}

	// null clears the name, an empty string is refused.
	data = member.Post("/api/revisions.update", map[string]any{"id": rev.Id, "name": nil}).Expect(t, http.StatusOK).Data()
	if v, ok := data["name"]; !ok || v != nil {
		t.Fatalf("expected a null name, got %v", data)
	}
	member.Post("/api/revisions.update", map[string]any{"id": rev.Id, "name": ""}).Expect(t, http.StatusBadRequest)
	member.Post("/api/revisions.update", map[string]any{"id": rev.Id}).Expect(t, http.StatusBadRequest)

	// Renaming writes no event.
	if names := f.pub.names(); len(names) != 1 || names[0] != "revisions.create" {
		t.Fatalf("unexpected events %v", names)
	}
}

func TestUpdateByAdmin(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	rev := f.revision(t, doc, f.member, nil)
	data := f.as(t, f.admin).Post("/api/revisions.update", map[string]any{"id": rev.Id, "name": "new name"}).Expect(t, http.StatusOK).Data()
	if data["name"] != "new name" {
		t.Fatalf("unexpected name %v", data["name"])
	}
}

func TestUpdateRequiresAuthorization(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.admin)
	rev := f.revision(t, doc, f.admin, nil)

	// Another member can update the document, but not the admin's revision.
	f.as(t, f.member).Post("/api/revisions.update", map[string]any{"id": rev.Id, "name": "new name"}).Expect(t, http.StatusForbidden)
	other := testutil.Team(t, f.app, "Other")
	outsider := testutil.User(t, f.app, other, "user@other.test", "admin")
	f.as(t, outsider).Post("/api/revisions.update", map[string]any{"id": rev.Id, "name": "new name"}).Expect(t, http.StatusForbidden)
}

// --- revisions.delete -------------------------------------------------------

func TestDelete(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	rev := f.revision(t, doc, f.member, nil)

	f.as(t, f.member).Post("/api/revisions.delete", map[string]any{"id": rev.Id}).Expect(t, http.StatusForbidden)
	res := f.as(t, f.admin).Post("/api/revisions.delete", map[string]any{"id": rev.Id}).Expect(t, http.StatusOK)
	if res.JSON["success"] != true {
		t.Fatalf("unexpected response %v", res.JSON)
	}

	// The revision keeps its place in the history, without its content.
	got, err := f.app.FindRecordById(revisions.Collection, rev.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetDateTime("deletedAt").IsZero() || got.GetString("title") != "" || got.GetString("content") != "null" && got.GetString("content") != "" {
		t.Fatalf("expected a cleared, deleted revision, got %v", got.PublicExport())
	}
	if names := f.pub.names(); len(names) != 2 || names[1] != "revisions.delete" {
		t.Fatalf("unexpected events %v", names)
	}
	f.as(t, f.admin).Post("/api/revisions.info", map[string]any{"id": rev.Id}).Expect(t, http.StatusNotFound)
	f.as(t, f.admin).Post("/api/revisions.delete", map[string]any{"id": rev.Id}).Expect(t, http.StatusNotFound)

	list := f.as(t, f.admin).Post("/api/revisions.list", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusOK).List()
	if len(list) != 1 || list[0]["deletedAt"] == nil {
		t.Fatalf("expected the deleted revision in the list, got %v", list)
	}
}

// --- revisions.list (revisions.test.ts) -------------------------------------

func TestListReturnsRevisionsWithoutContent(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	first := f.revision(t, doc, f.member, nil)
	f.save(t, first, map[string]any{"createdAt": types.NowDateTime().Add(-time.Hour)})
	second := f.revision(t, doc, f.admin, []string{f.viewer.Id, f.admin.Id, f.member.Id})

	res := f.as(t, f.member).Post("/api/revisions.list", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusOK)
	list := res.List()
	if len(list) != 2 || list[0]["id"] != second.Id || list[1]["id"] != first.Id || list[0]["title"] != "Plans" {
		t.Fatalf("unexpected revisions %v", list)
	}

	// The (potentially large) content is only loaded by revisions.info.
	if _, ok := list[0]["data"]; ok {
		t.Fatalf("expected no data, got %v", list[0])
	}
	if _, ok := list[0]["text"]; ok {
		t.Fatalf("expected no text, got %v", list[0])
	}

	// The author comes first, then the other collaborators in their order.
	var ids []any
	for _, c := range list[0]["collaborators"].([]any) {
		ids = append(ids, c.(map[string]any)["id"])
	}
	if fmt.Sprint(ids) != fmt.Sprint([]any{f.admin.Id, f.viewer.Id, f.member.Id}) {
		t.Fatalf("unexpected collaborators %v", ids)
	}
	if p := res.JSON["pagination"].(map[string]any); p["limit"] != float64(25) || p["offset"] != float64(0) {
		t.Fatalf("unexpected pagination %v", p)
	}

	asc := f.as(t, f.member).Post("/api/revisions.list", map[string]any{"documentId": doc.Id, "direction": "ASC"}).Expect(t, http.StatusOK).List()
	if asc[0]["id"] != first.Id {
		t.Fatalf("expected the oldest first, got %v", asc)
	}
	f.as(t, f.member).Post("/api/revisions.list", map[string]any{"documentId": doc.Id, "sort": "nope"}).Expect(t, http.StatusBadRequest)
	f.as(t, f.member).Post("/api/revisions.list", map[string]any{"documentId": doc.Id, "sort": ""}).Expect(t, http.StatusBadRequest)
	f.as(t, f.member).Post("/api/revisions.list", map[string]any{"documentId": doc.Id, "sort": nil}).Expect(t, http.StatusBadRequest)

	// Unnamed revisions sort as Postgres NULLs: last ascending, first descending.
	f.save(t, first, map[string]any{"name": "v1"})
	byName := func(direction string) any {
		return f.as(t, f.member).Post("/api/revisions.list", map[string]any{"documentId": doc.Id, "sort": "name", "direction": direction}).Expect(t, http.StatusOK).List()[0]["id"]
	}
	if byName("ASC") != first.Id || byName("DESC") != second.Id {
		t.Fatal("expected unnamed revisions last ascending and first descending")
	}
}

func TestListRequiresCollectionAccess(t *testing.T) {
	f := setup(t)
	private := f.collection(t, "")
	doc := f.doc(t, private, f.member)
	f.revision(t, doc, f.member, nil)
	f.as(t, f.member).Post("/api/revisions.list", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusForbidden)

	other := testutil.Team(t, f.app, "Other")
	outsider := testutil.User(t, f.app, other, "user@other.test", "member")
	f.as(t, outsider).Post("/api/revisions.list", map[string]any{"documentId": f.doc(t, f.open, f.member).Id}).Expect(t, http.StatusForbidden)
}

func TestListDeletedDocument(t *testing.T) {
	f := setup(t)
	readOnly := f.collection(t, "")
	doc := f.doc(t, readOnly, f.admin)
	testutil.Save(t, f.app, "user_permissions", map[string]any{
		"outlineCollectionId": readOnly.Id, "userId": f.admin.Id, "createdById": f.admin.Id, "permission": "admin",
	})
	testutil.Save(t, f.app, "user_permissions", map[string]any{
		"documentId": doc.Id, "userId": f.member.Id, "createdById": f.admin.Id, "permission": "read",
	})
	f.revision(t, doc, f.admin, nil)
	f.save(t, doc, map[string]any{"deletedAt": types.NowDateTime()})

	// History stays visible to those who could restore the document.
	list := f.as(t, f.admin).Post("/api/revisions.list", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusOK).List()
	if len(list) != 1 {
		t.Fatalf("expected one revision, got %v", list)
	}
	f.as(t, f.member).Post("/api/revisions.list", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusForbidden)
}

// --- Revision model (Revision.test.ts) --------------------------------------

func TestFindLatest(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	older := f.revision(t, doc, f.member, nil)
	f.save(t, older, map[string]any{"createdAt": types.NowDateTime().Add(-time.Hour)})
	f.save(t, doc, map[string]any{"title": "Changed"})
	latest := f.revision(t, doc, f.member, nil)

	got, err := revisions.FindLatest(f.app, doc.Id)
	if err != nil || got == nil || got.Id != latest.Id || got.GetString("title") != "Changed" {
		t.Fatalf("expected the latest revision, got %v %v", got, err)
	}
	before, err := revisions.Before(f.app, latest)
	if err != nil || before == nil || before.Id != older.Id {
		t.Fatalf("expected the older revision before, got %v %v", before, err)
	}
	if first, err := revisions.Before(f.app, older); err != nil || first != nil {
		t.Fatalf("expected nothing before the first revision, got %v %v", first, err)
	}
}

func TestFindByIDForDocument(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	rev := f.revision(t, doc, f.member, nil)
	other := f.doc(t, f.open, f.member)

	if got, err := revisions.FindByIDForDocument(f.app, rev.Id, doc.Id); err != nil || got == nil || got.Id != rev.Id {
		t.Fatalf("expected the revision, got %v %v", got, err)
	}
	if got, err := revisions.FindByIDForDocument(f.app, rev.Id, other.Id); err != nil || got != nil {
		t.Fatalf("expected nothing for another document, got %v %v", got, err)
	}
	if got, err := revisions.FindByIDForDocument(f.app, "not-a-uuid", doc.Id); err != nil || got != nil {
		t.Fatalf("expected nothing for a bad id, got %v %v", got, err)
	}

	// Like Postgres uuids, ids match in any letter case.
	if got, err := revisions.FindByIDForDocument(f.app, strings.ToUpper(rev.Id), doc.Id); err != nil || got == nil || got.Id != rev.Id {
		t.Fatalf("expected the revision for an uppercase id, got %v %v", got, err)
	}
	if got, err := revisions.FindByID(f.app, strings.ToUpper(rev.Id)); err != nil || got == nil || got.Id != rev.Id {
		t.Fatalf("expected the revision by id, got %v %v", got, err)
	}

	// Revisions have no urlId: a slug finds nothing rather than failing.
	if got, err := revisions.FindByID(f.app, revisions.LatestID(doc.Id)); err != nil || got != nil {
		t.Fatalf("expected nothing for a latest id, got %v %v", got, err)
	}
}

func TestFindLatestByUser(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	authored := f.revision(t, doc, f.member, nil)
	f.save(t, authored, map[string]any{"createdAt": types.NowDateTime().Add(-2 * time.Hour)})
	collaborated := f.revision(t, doc, f.admin, []string{f.viewer.Id, f.admin.Id})
	f.save(t, collaborated, map[string]any{"createdAt": types.NowDateTime().Add(-time.Hour)})
	f.revision(t, doc, f.admin, nil)

	if got, err := revisions.FindLatestByUser(f.app, doc.Id, f.member.Id); err != nil || got == nil || got.Id != authored.Id {
		t.Fatalf("expected the authored revision, got %v %v", got, err)
	}
	if got, err := revisions.FindLatestByUser(f.app, doc.Id, f.viewer.Id); err != nil || got == nil || got.Id != collaborated.Id {
		t.Fatalf("expected the collaborated revision, got %v %v", got, err)
	}
	outsider := testutil.User(t, f.app, f.team, "x@acme.test", "member")
	if got, err := revisions.FindLatestByUser(f.app, doc.Id, outsider.Id); err != nil || got != nil {
		t.Fatalf("expected nothing, got %v %v", got, err)
	}
}

func TestFindAt(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	now := time.Now()
	first := f.revision(t, doc, f.member, nil)
	f.save(t, first, map[string]any{"createdAt": now.Add(-2 * time.Hour)})
	second := f.revision(t, doc, f.member, nil)
	f.save(t, second, map[string]any{"createdAt": now.Add(-time.Hour)})

	if got, err := revisions.FindAt(f.app, doc.Id, now.Add(-90*time.Minute)); err != nil || got == nil || got.Id != first.Id {
		t.Fatalf("expected the first revision, got %v %v", got, err)
	}
	if got, err := revisions.FindAt(f.app, doc.Id, now.Add(-time.Hour)); err != nil || got == nil || got.Id != second.Id {
		t.Fatalf("expected the second revision at its own time, got %v %v", got, err)
	}
	if got, err := revisions.FindAt(f.app, doc.Id, now.Add(-3*time.Hour)); err != nil || got != nil {
		t.Fatalf("expected nothing before the first revision, got %v %v", got, err)
	}
}

func TestCreateFromDocument(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	f.save(t, doc, map[string]any{"icon": "🎉", "color": "#FF0000", "editorVersion": "15.0.0"})
	rev := f.revision(t, doc, f.member, nil)

	if rev.GetString("title") != "Plans" || rev.GetString("icon") != "🎉" || rev.GetString("color") != "#FF0000" ||
		rev.GetString("editorVersion") != "15.0.0" || rev.GetString("userId") != f.member.Id ||
		rev.GetDateTime("createdAt").String() != f.find(t, doc.Id).GetDateTime("updatedAt").String() {
		t.Fatalf("unexpected revision %v, document updated %v", rev.PublicExport(), f.find(t, doc.Id).GetDateTime("updatedAt"))
	}
	e := f.pub.events[0]
	if e.Name != "revisions.create" || e.ModelID != rev.Id || e.DocumentID != doc.Id || e.AuthType != "api" || e.ActorID != f.member.Id {
		t.Fatalf("unexpected event %+v", e)
	}
	if n, err := f.app.CountRecords("events", dbx.HashExp{"name": "revisions.create", "modelId": rev.Id}); err != nil || n != 1 {
		t.Fatalf("expected a stored event, got %d %v", n, err)
	}
}

func (f *fixture) find(t *testing.T, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById("documents", id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (f *fixture) count(t *testing.T, where dbx.Expression) int64 {
	t.Helper()
	n, err := f.app.CountRecords(revisions.Collection, where)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
