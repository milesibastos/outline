package relationships_test

// These tests port server/queues/processors/BacklinksProcessor.test.ts.

import (
	"context"
	"slices"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/relationships"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

type backlinksFixture struct {
	app  core.App
	b    relationships.Backlinks
	user *core.Record
	c    *core.Record
}

func newBacklinksFixture(t *testing.T) *backlinksFixture {
	t.Helper()
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	f := &backlinksFixture{app: app, b: relationships.Backlinks{Content: &content.Stub{}}}
	f.user = testutil.User(t, app, team, "ana@acme.test", "member")
	f.c = testutil.Collection(t, app, f.user, "Open", "read_write")
	return f
}

// mention is a document mention of target.
func mention(target *core.Record) map[string]any {
	return map[string]any{"type": "mention", "attrs": map[string]any{
		"id": "0b4f1c1e-0000-4000-8000-000000000001", "type": "document", "modelId": target.Id, "label": target.GetString("title"),
	}}
}

// link is a link to target's url.
func link(target *core.Record) map[string]any {
	href := urls.DocumentPath(target.GetString("title"), target.GetString("urlId"))
	return map[string]any{"type": "text", "text": target.GetString("title"), "marks": []any{
		map[string]any{"type": "link", "attrs": map[string]any{"href": href}},
	}}
}

// paragraphs is a document with each node in a paragraph.
func paragraphs(nodes ...map[string]any) map[string]any {
	out := []any{}
	for _, n := range nodes {
		out = append(out, map[string]any{"type": "paragraph", "content": []any{n}})
	}
	return map[string]any{"type": "doc", "content": out}
}

// doc creates a published document of the user's team with the content.
func (f *backlinksFixture) doc(t *testing.T, title string, data map[string]any) *core.Record {
	t.Helper()
	extra := map[string]any{}
	if data != nil {
		extra["content"] = data
	}
	return testutil.Document(t, f.app, f.c, f.user, title, extra)
}

func (f *backlinksFixture) perform(t *testing.T, name string, d *core.Record) {
	t.Helper()
	ev := events.Event{Name: name, DocumentID: d.Id, CollectionID: d.GetString("outlineCollectionId"), TeamID: d.GetString("teamId"), ActorID: f.user.Id, IP: "127.0.0.1"}
	if err := f.b.Perform(context.Background(), f.app, ev); err != nil {
		t.Fatal(err)
	}
}

// backlinks returns the ids of the documents that d links to.
func (f *backlinksFixture) backlinks(t *testing.T, d *core.Record) []string {
	t.Helper()
	var ids []string
	err := f.app.DB().Select("documentId").From("relationships").
		Where(dbx.HashExp{"reverseDocumentId": d.Id, "type": "backlink"}).OrderBy("documentId").Column(&ids)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func (f *backlinksFixture) setContent(t *testing.T, d *core.Record, data map[string]any) {
	t.Helper()
	d.Set("content", data)
	if err := f.app.Save(d); err != nil {
		t.Fatal(err)
	}
}

func TestBacklinksPublish(t *testing.T) {
	f := newBacklinksFixture(t)

	// should create new backlink records
	other := f.doc(t, "Other", nil)
	d := f.doc(t, "Linking", paragraphs(link(other)))
	f.perform(t, "documents.publish", d)
	if got := f.backlinks(t, d); !slices.Equal(got, []string{other.Id}) {
		t.Fatalf("expected a backlink to %s, got %v", other.Id, got)
	}
	rel, err := f.app.FindFirstRecordByFilter("relationships", "reverseDocumentId = {:id}", dbx.Params{"id": d.Id})
	if err != nil || rel.GetString("userId") != f.user.Id {
		t.Fatalf("expected the last editor as the user, got %v %v", rel, err)
	}

	// Publishing again adds no second backlink.
	f.perform(t, "documents.publish", d)
	if got := f.backlinks(t, d); len(got) != 1 {
		t.Fatalf("expected one backlink, got %v", got)
	}

	// should not fail when linked document is destroyed
	gone := f.doc(t, "Gone", nil)
	gone.Set("deletedAt", types.NowDateTime())
	if err := f.app.Save(gone); err != nil {
		t.Fatal(err)
	}
	d = f.doc(t, "Linking", paragraphs(link(gone)))
	f.perform(t, "documents.publish", d)
	if got := f.backlinks(t, d); len(got) != 0 {
		t.Fatalf("expected no backlinks, got %v", got)
	}

	// should not create backlink records for cross-team links
	otherTeam := testutil.Team(t, f.app, "Other")
	outsider := testutil.User(t, f.app, otherTeam, "out@other.test", "member")
	foreign := testutil.Document(t, f.app, testutil.Collection(t, f.app, outsider, "Theirs", "read_write"), outsider, "Foreign", nil)
	d = f.doc(t, "Linking", paragraphs(link(foreign), mention(foreign)))
	f.perform(t, "documents.publish", d)
	if got := f.backlinks(t, d); len(got) != 0 {
		t.Fatalf("expected no backlinks, got %v", got)
	}

	// should create one backlink per target for mixed UUID and slug links
	first, second := f.doc(t, "First", nil), f.doc(t, "Second", nil)
	d = f.doc(t, "Linking", paragraphs(mention(first), link(first), link(second)))
	f.perform(t, "documents.publish", d)
	want := []string{first.Id, second.Id}
	slices.Sort(want)
	if got := f.backlinks(t, d); !slices.Equal(got, want) {
		t.Fatalf("expected backlinks %v, got %v", want, got)
	}

	// A document does not link to itself, and templates are not linked.
	tmpl := testutil.Document(t, f.app, f.c, f.user, "Template", map[string]any{"template": true})
	self := f.doc(t, "Self", nil)
	f.setContent(t, self, paragraphs(mention(self), link(tmpl)))
	f.perform(t, "documents.publish", self)
	if got := f.backlinks(t, self); len(got) != 0 {
		t.Fatalf("expected no backlinks, got %v", got)
	}
}

func TestBacklinksUpdate(t *testing.T) {
	f := newBacklinksFixture(t)

	// should create new backlink records (also without previous revisions)
	other := f.doc(t, "Other", nil)
	d := f.doc(t, "Linking", nil)
	f.setContent(t, d, paragraphs(link(other)))
	f.perform(t, "documents.update", d)
	if got := f.backlinks(t, d); !slices.Equal(got, []string{other.Id}) {
		t.Fatalf("expected a backlink to %s, got %v", other.Id, got)
	}

	// should destroy removed backlink records
	another := f.doc(t, "Another", nil)
	d = f.doc(t, "Linking", paragraphs(link(other), link(another)))
	f.perform(t, "documents.publish", d)
	f.setContent(t, d, paragraphs(map[string]any{"type": "text", "text": "First link is gone"}, link(another)))
	f.perform(t, "documents.update", d)
	if got := f.backlinks(t, d); !slices.Equal(got, []string{another.Id}) {
		t.Fatalf("expected a backlink to %s, got %v", another.Id, got)
	}

	// Removing every link removes every backlink.
	f.setContent(t, d, paragraphs(map[string]any{"type": "text", "text": "No links"}))
	f.perform(t, "documents.update", d)
	if got := f.backlinks(t, d); len(got) != 0 {
		t.Fatalf("expected no backlinks, got %v", got)
	}

	// Backlinks are only created for published documents.
	draft := f.doc(t, "Draft", paragraphs(link(other)))
	draft.Set("publishedAt", "")
	if err := f.app.Save(draft); err != nil {
		t.Fatal(err)
	}
	f.perform(t, "documents.update", draft)
	if got := f.backlinks(t, draft); len(got) != 0 {
		t.Fatalf("expected no backlinks for a draft, got %v", got)
	}
}

func TestBacklinksDelete(t *testing.T) {
	f := newBacklinksFixture(t)

	// should destroy related backlinks, both ways
	other := f.doc(t, "Other", nil)
	d := f.doc(t, "Linking", nil)
	f.setContent(t, d, paragraphs(link(other)))
	f.perform(t, "documents.update", d)
	back := f.doc(t, "Back", paragraphs(mention(d)))
	f.perform(t, "documents.publish", back)
	f.perform(t, "documents.delete", d)
	if got := f.backlinks(t, d); len(got) != 0 {
		t.Fatalf("expected no backlinks, got %v", got)
	}
	if got := f.backlinks(t, back); len(got) != 0 {
		t.Fatalf("expected the backlink to the deleted document to go, got %v", got)
	}
}
