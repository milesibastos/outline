package documents

// These tests port server/queues/tasks/DetachDraftsFromCollectionTask.test.ts,
// server/queues/processors/DocumentArchivedProcessor.test.ts and
// server/queues/tasks/DuplicateCollectionDocumentsTask.test.ts, with the Go
// server's own checks after them. CollectionsProcessor has no Node test.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/relationships"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

const testIP = "127.0.0.1"

// draft creates a draft in c, under parent unless it is "".
func (f *exportFixture) draft(t *testing.T, c *core.Record, title, parent string) *core.Record {
	t.Helper()
	d := f.doc(t, c, title, "text")
	d.Set("publishedAt", "")
	d.Set("parentDocumentId", parent)
	if err := f.app.Save(d); err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *exportFixture) reload(t *testing.T, rec *core.Record) *core.Record {
	t.Helper()
	fresh, err := f.app.FindRecordById(rec.Collection().Name, rec.Id)
	if err != nil {
		t.Fatal(err)
	}
	return fresh
}

func (f *exportFixture) detach(t *testing.T, c *core.Record) {
	t.Helper()
	if err := DetachDrafts(context.Background(), f.app, DetachDraftsProps{CollectionID: c.Id, ActorID: f.user.Id, IP: testIP}); err != nil {
		t.Fatal(err)
	}
}

func TestDetachDraftsFromCollection(t *testing.T) {
	f := newExportFixture(t)

	// should detach drafts from deleted collection
	deleted := f.collection(t, "Deleted")
	draft := f.draft(t, deleted, "test", "")
	f.set(t, deleted, "deletedAt", types.NowDateTime())
	f.detach(t, deleted)
	if got := f.reload(t, draft); got.GetString("deletedAt") != "" || got.GetString("outlineCollectionId") != "" {
		t.Fatalf("expected a detached draft, got %v", got.PublicExport())
	}

	// should detach drafts from archived collection, with the actor as the
	// last editor (the draft was last edited by its author)
	actor := testutil.User(t, f.app, f.team, "bo@acme.test", "admin")
	archived := f.collection(t, "Archived")
	draft = f.draft(t, archived, "test", "")
	f.set(t, archived, "archivedAt", types.NowDateTime())
	if err := DetachDrafts(context.Background(), f.app, DetachDraftsProps{CollectionID: archived.Id, ActorID: actor.Id, IP: testIP}); err != nil {
		t.Fatal(err)
	}
	got := f.reload(t, draft)
	if got.GetString("archivedAt") != "" || got.GetString("deletedAt") != "" || got.GetString("outlineCollectionId") != "" {
		t.Fatalf("expected a detached draft, got %v", got.PublicExport())
	}
	if got.GetString("lastModifiedById") != actor.Id {
		t.Fatalf("expected the actor as the last editor, got %v", got.PublicExport())
	}
}

func TestDetachDraftsKeepsOthers(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Plans")
	published := f.doc(t, c, "Published", "text")
	parent := f.draft(t, c, "Parent", "")
	child := f.draft(t, c, "Child", parent.Id)
	deletedDraft := f.draft(t, c, "Deleted", "")
	f.set(t, deletedDraft, "deletedAt", types.NowDateTime())
	pin := testutil.Save(t, f.app, "pins", map[string]any{"documentId": child.Id, "outlineCollectionId": c.Id, "teamId": f.team.Id, "createdById": f.user.Id, "index": "a"})

	// An active collection keeps its drafts.
	f.detach(t, c)
	if f.reload(t, parent).GetString("outlineCollectionId") != c.Id {
		t.Fatal("expected the drafts of an active collection to stay")
	}

	f.set(t, c, "archivedAt", types.NowDateTime())
	f.detach(t, c)

	// Published documents stay, drafts leave with their children at the
	// top level, deleted drafts too, and pins to the collection go.
	if f.reload(t, published).GetString("outlineCollectionId") != c.Id {
		t.Fatal("expected the published document to stay")
	}
	for _, d := range []*core.Record{parent, child, deletedDraft} {
		if got := f.reload(t, d); got.GetString("outlineCollectionId") != "" || got.GetString("parentDocumentId") != "" {
			t.Fatalf("expected %q detached, got %v", d.GetString("title"), got.PublicExport())
		}
	}
	if _, err := f.app.FindRecordById("pins", pin.Id); err == nil {
		t.Fatal("expected the pin to be removed")
	}

	// A missing actor detaches nothing.
	other := f.collection(t, "Other")
	draft := f.draft(t, other, "Draft", "")
	f.set(t, other, "deletedAt", types.NowDateTime())
	if err := DetachDrafts(context.Background(), f.app, DetachDraftsProps{CollectionID: other.Id, ActorID: "0b4f1c1e-0000-4000-8000-00000000dead"}); err != nil {
		t.Fatal(err)
	}
	if f.reload(t, draft).GetString("outlineCollectionId") != other.Id {
		t.Fatal("expected the draft to stay without an actor")
	}
}

// archiveEvent is the documents.archive event of d by actor.
func (f *exportFixture) archiveEvent(d, actor *core.Record) events.Event {
	return events.Event{Name: "documents.archive", DocumentID: d.Id, CollectionID: d.GetString("outlineCollectionId"), ActorID: actor.Id, TeamID: f.team.Id, IP: testIP}
}

func TestDocumentArchivedProcessor(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Plans")
	other := testutil.User(t, f.app, f.team, "other@acme.test", "member")

	// should remove document from actor's starred documents, and should not
	// remove document from other users' starred documents
	d := f.doc(t, c, "Plan", "text")
	for _, u := range []*core.Record{f.user, other} {
		testutil.Save(t, f.app, "stars", map[string]any{"userId": u.Id, "documentId": d.Id, "index": "a"})
	}
	if err := documentArchived(context.Background(), f.app, f.archiveEvent(d, f.user)); err != nil {
		t.Fatal(err)
	}
	if testutil.Count(t, f.app, "stars", dbx.HashExp{"userId": f.user.Id, "documentId": d.Id}) != 0 || testutil.Count(t, f.app, "stars", dbx.HashExp{"userId": other.Id, "documentId": d.Id}) != 1 {
		t.Fatal("expected only the actor's star to be removed")
	}

	// should not fail if document is not starred by actor
	unstarred := f.doc(t, c, "Unstarred", "text")
	if err := documentArchived(context.Background(), f.app, f.archiveEvent(unstarred, f.user)); err != nil {
		t.Fatal(err)
	}
}

// startQueue runs a real queue with the processors registered.
func (f *exportFixture) startQueue(t *testing.T) *jobs.Queue {
	t.Helper()
	q := jobs.New(f.app, jobs.Config{PollInterval: 20 * time.Millisecond})
	RegisterProcessors(q, f.deps)
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Stop)
	return q
}

// waitFor polls done until it holds, or fails with the message of fail.
func waitFor(t *testing.T, done func() bool, fail func() string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(fail())
		}
	}
}

func TestCollectionsProcessor(t *testing.T) {
	f := newExportFixture(t)
	q := f.startQueue(t)

	c := f.collection(t, "Default")
	draft := f.draft(t, c, "Draft", "")
	f.set(t, f.team, "defaultCollectionId", c.Id)

	publish := func(name string, c *core.Record) {
		t.Helper()
		ev := events.Event{Name: name, CollectionID: c.Id, ActorID: f.user.Id, TeamID: f.team.Id, IP: testIP}
		if err := q.Publish(f.app, ev); err != nil {
			t.Fatal(err)
		}
	}

	// Deleting the default collection clears it and detaches its drafts.
	f.set(t, c, "deletedAt", types.NowDateTime())
	publish("collections.delete", c)
	var team, d *core.Record
	waitFor(t, func() bool {
		team, d = f.reload(t, f.team), f.reload(t, draft)
		return team.GetString("defaultCollectionId") == "" && d.GetString("outlineCollectionId") == ""
	}, func() string {
		return fmt.Sprintf("expected the default cleared and the draft detached, got %q and %v", team.GetString("defaultCollectionId"), d.PublicExport())
	})
}

func (f *exportFixture) duplicateProps(original, c *core.Record) collections.DuplicateDocumentsProps {
	return collections.DuplicateDocumentsProps{CollectionID: c.Id, OriginalCollectionID: original.Id, ActorID: f.user.Id, IP: testIP}
}

// duplicateInto runs DuplicateCollectionDocumentsTask from original into c,
// and returns the documents of c.
func (f *exportFixture) duplicateInto(t *testing.T, original, c *core.Record) []*core.Record {
	t.Helper()
	h := &handlers{deps: f.deps}
	if err := h.duplicateCollectionDocuments(context.Background(), f.app, f.duplicateProps(original, c)); err != nil {
		t.Fatal(err)
	}
	return f.documentsIn(t, c)
}

func (f *exportFixture) documentsIn(t *testing.T, c *core.Record) []*core.Record {
	t.Helper()
	docs, err := f.app.FindAllRecords(documentsName, dbx.HashExp{"outlineCollectionId": c.Id})
	if err != nil {
		t.Fatal(err)
	}
	return docs
}

// duplicateOf finds the duplicate of the original among docs.
func duplicateOf(t *testing.T, docs []*core.Record, original *core.Record) *core.Record {
	t.Helper()
	for _, d := range docs {
		meta := map[string]any{}
		_ = d.UnmarshalJSONField("sourceMetadata", &meta)
		if meta["originalDocumentId"] == original.Id {
			return d
		}
	}
	t.Fatalf("no duplicate of %s", original.GetString("title"))
	return nil
}

func TestDuplicateCollectionDocuments(t *testing.T) {
	// should duplicate documents into the collection
	f := newExportFixture(t)
	original, c := f.collection(t, "Original"), f.collection(t, "Copy")
	parent := f.doc(t, original, "Parent", "text")
	child := f.doc(t, original, "Child", "text")
	f.set(t, child, "parentDocumentId", parent.Id)
	f.structure(t, original, node(parent, node(child)))

	docs := f.duplicateInto(t, original, c)
	if len(docs) != 2 {
		t.Fatalf("expected 2 duplicates, got %d", len(docs))
	}
	dupParent, dupChild := duplicateOf(t, docs, parent), duplicateOf(t, docs, child)
	if dupParent.GetString("parentDocumentId") != "" || dupParent.GetString("title") != parent.GetString("title") || dupParent.GetString("publishedAt") == "" {
		t.Fatalf("unexpected parent duplicate %v", dupParent.PublicExport())
	}
	if dupChild.GetString("parentDocumentId") != dupParent.Id {
		t.Fatalf("expected the child under the parent's duplicate, got %v", dupChild.PublicExport())
	}
}

func TestDuplicateCollectionDocumentsRemapsLinks(t *testing.T) {
	// should remap links between documents in different trees
	f := newExportFixture(t)
	original, c := f.collection(t, "Original"), f.collection(t, "Copy")
	second := f.doc(t, original, "second", "text")
	path := urls.DocumentPath("second", second.GetString("urlId"))
	link := func(href string) map[string]any {
		return map[string]any{"type": "paragraph", "content": []any{map[string]any{
			"type": "text", "text": "second",
			"marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": href}}},
		}}}
	}
	first := f.doc(t, original, "first")
	f.set(t, first, "content", map[string]any{"type": "doc", "content": []any{link(path), link("https://wiki.example.com" + path)}})
	f.structure(t, original, node(second), node(first))

	docs := f.duplicateInto(t, original, c)
	dupFirst, dupSecond := duplicateOf(t, docs, first), duplicateOf(t, docs, second)
	queued, ok := f.deps.Jobs.(*testutil.Jobs)
	if !ok {
		t.Fatal("expected the fixture's jobs to be recorded")
	}
	if n := len(queued.Named(relationships.BacklinksProcessor)); n != 0 {
		t.Fatalf("expected no backlinks queued again for a run in one transaction, got %d", n)
	}

	// The duplicates keep the original's order.
	if nodes := Structure(f.reload(t, c)); len(nodes) != 2 || nodes[0].ID != dupSecond.Id || nodes[1].ID != dupFirst.Id {
		t.Fatalf("expected the duplicates in the original's order, got %v", nodes)
	}
	raw, err := json.Marshal(dupFirst.Get("content"))
	if err != nil {
		t.Fatal(err)
	}
	newPath := urls.DocumentPath(dupSecond.GetString("title"), dupSecond.GetString("urlId"))
	text := string(raw)
	if !strings.Contains(text, `"href":"`+newPath+`"`) || !strings.Contains(text, `"href":"https://wiki.example.com`+newPath+`"`) || strings.Contains(text, second.GetString("urlId")) {
		t.Fatalf("expected the links remapped to %s, got %s", newPath, text)
	}
}

func TestDuplicateCollectionDocumentsSkipsDrafts(t *testing.T) {
	// should not duplicate drafts
	f := newExportFixture(t)
	original, c := f.collection(t, "Original"), f.collection(t, "Copy")
	f.doc(t, original, "Published", "text")
	f.draft(t, original, "Draft", "")
	if n := len(f.duplicateInto(t, original, c)); n != 1 {
		t.Fatalf("expected 1 duplicate, got %d", n)
	}
}

// Go-only: the roots are loaded without drafts, so the actor's drafts
// among their children are not duplicated, which would publish them.
func TestDuplicateCollectionDocumentsSkipsChildDrafts(t *testing.T) {
	f := newExportFixture(t)
	original, c := f.collection(t, "Original"), f.collection(t, "Copy")
	parent := f.doc(t, original, "Parent", "text")
	child := f.doc(t, original, "Child", "text")
	f.set(t, child, "parentDocumentId", parent.Id)
	f.draft(t, original, "Child draft", parent.Id)
	f.structure(t, original, node(parent, node(child)))
	docs := f.duplicateInto(t, original, c)
	if len(docs) != 2 {
		t.Fatalf("expected the parent and its published child duplicated, got %d", len(docs))
	}
	duplicateOf(t, docs, parent)
	duplicateOf(t, docs, child)
}

func TestDuplicateCollectionDocumentsNoop(t *testing.T) {
	f := newExportFixture(t)
	original := f.collection(t, "Original")
	f.doc(t, original, "Published", "text")

	// should do nothing when the collection has been deleted
	deleted := f.collection(t, "Deleted")
	f.set(t, deleted, "deletedAt", types.NowDateTime())
	if docs := f.duplicateInto(t, original, deleted); len(docs) != 0 {
		t.Fatalf("expected no duplicates in a deleted collection, got %d", len(docs))
	}

	// Go-only: nor once it is archived.
	archived := f.collection(t, "Archived")
	f.set(t, archived, "archivedAt", types.NowDateTime())
	if docs := f.duplicateInto(t, original, archived); len(docs) != 0 {
		t.Fatalf("expected no duplicates in an archived collection, got %d", len(docs))
	}

	// Go-only: nor without the actor.
	c := f.collection(t, "Copy")
	f.set(t, f.user, "deletedAt", types.NowDateTime())
	if docs := f.duplicateInto(t, original, c); len(docs) != 0 {
		t.Fatalf("expected no duplicates without the actor, got %d", len(docs))
	}
}

// Go-only: archived documents are not duplicated.
func TestDuplicateCollectionDocumentsSkipsArchived(t *testing.T) {
	f := newExportFixture(t)
	original, c := f.collection(t, "Original"), f.collection(t, "Copy")
	f.doc(t, original, "Active", "text")
	archived := f.doc(t, original, "Archived", "text")
	f.set(t, archived, "archivedAt", types.NowDateTime())
	if docs := f.duplicateInto(t, original, c); len(docs) != 1 || docs[0].GetString("title") != "Active" {
		t.Fatalf("expected only the active document duplicated, got %d", len(docs))
	}
}

// The task runs on a real queue from its enqueued props, keyed as
// collections.duplicate enqueues them.
func TestDuplicateCollectionDocumentsQueued(t *testing.T) {
	f := newExportFixture(t)
	q := f.startQueue(t)

	original, c := f.collection(t, "Original"), f.collection(t, "Copy")
	f.doc(t, original, "Published", "text")
	if err := q.Enqueue(f.app, collections.DuplicateDocumentsTask, f.duplicateProps(original, c)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(f.documentsIn(t, c)) == 1 }, func() string { return "expected the document duplicated by the queued task" })
}

// Go-only: a retry after a run that finished, for a process killed before
// its job was deleted, duplicates nothing again.
func TestDuplicateCollectionDocumentsRetryIsIdempotent(t *testing.T) {
	f := newExportFixture(t)
	original, c := f.collection(t, "Original"), f.collection(t, "Copy")
	parent := f.doc(t, original, "Parent", "text")
	child := f.doc(t, original, "Child", "text")
	f.set(t, child, "parentDocumentId", parent.Id)
	f.structure(t, original, node(parent, node(child)))

	first := f.duplicateInto(t, original, c)
	structure := Structure(f.reload(t, c))
	if again := f.duplicateInto(t, original, c); len(again) != len(first) || len(first) != 2 {
		t.Fatalf("expected the 2 duplicates kept, got %d then %d", len(first), len(again))
	}
	if got := Structure(f.reload(t, c)); len(got) != 1 || len(structure) != 1 || got[0].ID != structure[0].ID || len(got[0].Children) != 1 {
		t.Fatalf("expected the structure unchanged, got %v", got)
	}
}

// Go-only: a retry after a run stopped between transactions duplicates
// only the trees left, with the ids that links in the trees already
// written point at.
func TestDuplicateCollectionDocumentsResumes(t *testing.T) {
	f := newExportFixture(t)
	original, c := f.collection(t, "Original"), f.collection(t, "Copy")
	second := f.doc(t, original, "second", "text")
	path := urls.DocumentPath("second", second.GetString("urlId"))
	first := f.doc(t, original, "first")
	f.set(t, first, "content", map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{
		"type": "text", "text": "second",
		"marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": path}}},
	}}}}})
	f.structure(t, original, node(second), node(first))

	// As if the first run had stopped once the tree of first, written
	// first, committed: first's copy already links to the id second's copy
	// was to have.
	docs := f.duplicateInto(t, original, c)
	dupFirst, dupSecond := duplicateOf(t, docs, first), duplicateOf(t, docs, second)
	queued, ok := f.deps.Jobs.(*testutil.Jobs)
	if !ok {
		t.Fatal("expected the fixture's jobs to be recorded")
	}
	if n := len(queued.Named(relationships.BacklinksProcessor)); n != 0 {
		t.Fatalf("expected no backlinks queued again for a run in one transaction, got %d", n)
	}
	if _, err := f.app.DB().Delete(documentsName, dbx.HashExp{"id": dupSecond.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	f.structure(t, c, node(dupFirst))

	docs = f.duplicateInto(t, original, c)
	resumed := duplicateOf(t, docs, second)
	if len(docs) != 2 || duplicateOf(t, docs, first).Id != dupFirst.Id {
		t.Fatalf("expected only second duplicated again, got %d documents", len(docs))
	}
	if resumed.Id != dupSecond.Id || resumed.GetString("urlId") != dupSecond.GetString("urlId") {
		t.Fatalf("expected the copy of second to get the same id and urlId, got %s and %s", resumed.Id, resumed.GetString("urlId"))
	}
	raw, err := json.Marshal(dupFirst.Get("content"))
	if err != nil {
		t.Fatal(err)
	}
	newPath := urls.DocumentPath(resumed.GetString("title"), resumed.GetString("urlId"))
	if !strings.Contains(string(raw), `"href":"`+newPath+`"`) {
		t.Fatalf("expected first's link to point at the copy %s, got %s", newPath, raw)
	}
	if nodes := Structure(f.reload(t, c)); len(nodes) != 2 || nodes[0].ID != resumed.Id || nodes[1].ID != dupFirst.Id {
		t.Fatalf("expected both copies in the original's order, got %v", nodes)
	}

	// first's copy was published before second's copy existed, so its
	// backlinks are made again once the run ends.
	relinked := queued.Named(relationships.BacklinksProcessor)
	if len(relinked) != 1 {
		t.Fatalf("expected backlinks queued again for first's copy only, got %v", relinked)
	}
	ev, ok := relinked[0].(events.Event)
	if !ok || ev.Name != "documents.publish" || ev.DocumentID != dupFirst.Id {
		t.Fatalf("expected a documents.publish event for first's copy, got %v", relinked[0])
	}
	if err := (relationships.Backlinks{Content: f.deps.Content}).Perform(context.Background(), f.app, ev); err != nil {
		t.Fatal(err)
	}
	backlink, err := f.app.FindFirstRecordByFilter("relationships", "type = 'backlink' && documentId = {:to} && reverseDocumentId = {:from}", dbx.Params{"to": resumed.Id, "from": dupFirst.Id})
	if err != nil || backlink == nil {
		t.Fatalf("expected a backlink from first's copy to second's, got %v", err)
	}
}
