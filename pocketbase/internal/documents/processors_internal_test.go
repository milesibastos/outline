package documents

// These tests port server/queues/tasks/DetachDraftsFromCollectionTask.test.ts
// and server/queues/processors/DocumentArchivedProcessor.test.ts, with the
// Go server's own checks after them. CollectionsProcessor has no Node test.

import (
	"context"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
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

func TestCollectionsProcessor(t *testing.T) {
	f := newExportFixture(t)
	q := jobs.New(f.app, jobs.Config{PollInterval: 20 * time.Millisecond})
	RegisterProcessors(q)
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Stop)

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
	deadline := time.Now().Add(10 * time.Second)
	for {
		team, d := f.reload(t, f.team), f.reload(t, draft)
		if team.GetString("defaultCollectionId") == "" && d.GetString("outlineCollectionId") == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected the default cleared and the draft detached, got %q and %v", team.GetString("defaultCollectionId"), d.PublicExport())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
