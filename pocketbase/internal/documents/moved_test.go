package documents_test

import (
	"context"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// The tests below port server/queues/processors/DocumentMovedProcessor.test.ts.
// Each one checks a user membership and a group membership together, as the
// Node tests do.

// grants is a user membership and a group membership on one document.
type grants struct{ user, group *core.Record }

func (f *fixture) group(t *testing.T, name string) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, "groups", map[string]any{"name": name, "teamId": f.team.Id, "createdById": f.admin.Id})
}

// grant is UserMembership.create and GroupMembership.create on d: the
// membership hooks copy them to its published descendants.
func (f *fixture) grant(t *testing.T, d, user, group *core.Record) grants {
	t.Helper()
	m := func(table, key, id string) *core.Record {
		return testutil.Save(t, f.app, table, map[string]any{key: id, "documentId": d.Id, "createdById": f.admin.Id, "permission": "read_write"})
	}
	return grants{m("user_permissions", "userId", user.Id), m("group_permissions", "groupId", group.Id)}
}

// revoke is UserMembership.destroy and GroupMembership.destroy of the
// user's and the group's memberships on d. Group memberships are paranoid.
func (f *fixture) revoke(t *testing.T, d, user, group *core.Record) {
	t.Helper()
	if _, err := f.app.DB().Delete("user_permissions", dbx.HashExp{"documentId": d.Id, "userId": user.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.DB().Update("group_permissions", dbx.Params{"deletedAt": "2026-01-01 00:00:00.000Z"}, dbx.HashExp{"documentId": d.Id, "groupId": group.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
}

// expectSources fails unless the user's and the group's live memberships
// on d are each one copy of want, or none when want is nil.
func (f *fixture) expectSources(t *testing.T, d, user, group *core.Record, want *grants) {
	t.Helper()
	users, groups := []string{}, []string{}
	if want != nil {
		users, groups = []string{want.user.Id}, []string{want.group.Id}
	}
	f.expectSourceIDs(t, d, user, group, users, groups)
}

// expectSourceIDs fails unless the sourceIds of the user's and the group's
// live memberships on d are the wanted ones, "" for a direct membership.
func (f *fixture) expectSourceIDs(t *testing.T, d, user, group *core.Record, users, groups []string) {
	t.Helper()
	ids := func(table string, where dbx.HashExp) []string {
		var ms []*core.Record
		if err := f.app.RecordQuery(table).AndWhere(where).All(&ms); err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, m := range ms {
			out = append(out, m.GetString("sourceId"))
		}
		return out
	}
	u := ids("user_permissions", dbx.HashExp{"documentId": d.Id, "userId": user.Id})
	g := ids("group_permissions", dbx.HashExp{"documentId": d.Id, "groupId": group.Id, "deletedAt": ""})
	if !slices.Equal(u, users) || !slices.Equal(g, groups) {
		t.Fatalf("%s: user sources %v, group sources %v; want %v and %v", d.GetString("title"), u, g, users, groups)
	}
}

// reparent is the move itself, which the processor follows.
func (f *fixture) reparent(t *testing.T, d *core.Record, parentID string) {
	t.Helper()
	if _, err := f.app.DB().Update("documents", dbx.Params{"parentDocumentId": parentID}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
}

// moved runs the processor for the event called name on d. A move's
// changeset lists a new parent, as the Go processor skips moves that keep
// it; Node's tests send no changeset.
func (f *fixture) moved(t *testing.T, name string, d *core.Record) {
	t.Helper()
	ev := events.Event{Name: name, DocumentID: d.Id}
	if name == "documents.move" {
		ev.Changes = &events.Changes{Attributes: map[string]any{"parentDocumentId": "new"}, Previous: map[string]any{"parentDocumentId": "old"}}
	}
	if err := documents.DocumentMoved(context.Background(), f.app, ev); err != nil {
		t.Fatal(err)
	}
}

func TestDocumentMovedAddsParentMemberships(t *testing.T) {
	f := setup(t)
	group := f.group(t, "Team")
	top := f.doc(t, f.open, f.admin, "Top", nil)
	child := f.doc(t, nil, f.admin, "Child", map[string]any{"parentDocumentId": top.Id})
	source := f.grant(t, top, f.other, group)
	f.revoke(t, child, f.other, group)

	f.moved(t, "documents.move", child)
	f.expectSources(t, child, f.other, group, &source)
}

func TestDocumentMovedLeavesSiblings(t *testing.T) {
	f := setup(t)
	group := f.group(t, "Team")
	top := f.doc(t, f.open, f.admin, "Top", nil)
	doc1 := f.doc(t, nil, f.admin, "Doc 1", map[string]any{"parentDocumentId": top.Id})
	doc2 := f.doc(t, nil, f.admin, "Doc 2", map[string]any{"parentDocumentId": top.Id})
	f.grant(t, top, f.other, group)
	f.revoke(t, doc2, f.other, group)

	f.moved(t, "documents.move", doc1)
	f.expectSources(t, doc2, f.other, group, nil)
}

func TestDocumentMovedCreatesNoDuplicates(t *testing.T) {
	f := setup(t)
	group := f.group(t, "Team")
	top := f.doc(t, f.open, f.admin, "Top", nil)
	doc1 := f.doc(t, nil, f.admin, "Doc 1", map[string]any{"parentDocumentId": top.Id})
	doc2 := f.doc(t, nil, f.admin, "Doc 2", map[string]any{"parentDocumentId": top.Id})
	source := f.grant(t, top, f.other, group)

	f.moved(t, "documents.move", doc1)
	for _, d := range []*core.Record{doc1, doc2} {
		f.expectSources(t, d, f.other, group, &source)
	}
}

func TestDocumentMovedReachesDescendants(t *testing.T) {
	f := setup(t)
	group := f.group(t, "Team")
	top := f.doc(t, f.open, f.admin, "Top", nil)
	child := f.doc(t, nil, f.admin, "Child", map[string]any{"parentDocumentId": top.Id})
	grandChild := f.doc(t, nil, f.admin, "Grandchild", map[string]any{"parentDocumentId": child.Id})
	greatGrandChild := f.doc(t, nil, f.admin, "Great-grandchild", map[string]any{"parentDocumentId": grandChild.Id})
	source := f.grant(t, top, f.other, group)
	for _, d := range []*core.Record{child, grandChild, greatGrandChild} {
		f.revoke(t, d, f.other, group)
	}

	f.moved(t, "documents.move", child)
	for _, d := range []*core.Record{child, grandChild, greatGrandChild} {
		f.expectSources(t, d, f.other, group, &source)
	}
}

func TestDocumentMovedDropsPreviousParentMemberships(t *testing.T) {
	f := setup(t)
	group, group2 := f.group(t, "Team"), f.group(t, "Other team")
	parent := f.doc(t, f.open, f.admin, "Parent", nil)
	child := f.doc(t, nil, f.admin, "Child", map[string]any{"parentDocumentId": parent.Id})
	newParent := f.doc(t, f.open, f.admin, "New parent", nil)
	old := f.grant(t, parent, f.other, group)
	fresh := f.grant(t, newParent, f.viewer, group2)
	f.expectSources(t, child, f.other, group, &old)

	f.reparent(t, child, newParent.Id)
	f.moved(t, "documents.move", child)
	f.expectSources(t, child, f.other, group, nil)
	f.expectSources(t, child, f.viewer, group2, &fresh)
}

func TestDocumentMovedToRootDropsSourcedMemberships(t *testing.T) {
	f := setup(t)
	group, group2 := f.group(t, "Team"), f.group(t, "Other team")
	parent := f.doc(t, f.open, f.admin, "Parent", nil)
	child := f.doc(t, nil, f.admin, "Child", map[string]any{"parentDocumentId": parent.Id})
	f.grant(t, parent, f.other, group)
	f.grant(t, child, f.viewer, group2)

	f.reparent(t, child, "")
	f.moved(t, "documents.move", child)
	f.expectSources(t, child, f.other, group, nil)

	// Direct memberships stay.
	f.expectSourceIDs(t, child, f.viewer, group2, []string{""}, []string{""})
}

func TestDocumentMovedKeepsOwnMembershipCopies(t *testing.T) {
	f := setup(t)
	group := f.group(t, "Team")
	d := f.doc(t, f.open, f.admin, "Document", nil)
	child := f.doc(t, nil, f.admin, "Child", map[string]any{"parentDocumentId": d.Id})
	grandChild := f.doc(t, nil, f.admin, "Grandchild", map[string]any{"parentDocumentId": child.Id})
	own := f.grant(t, d, f.other, group)

	f.moved(t, "documents.move", d)
	f.expectSourceIDs(t, d, f.other, group, []string{""}, []string{""})
	for _, c := range []*core.Record{child, grandChild} {
		f.expectSources(t, c, f.other, group, &own)
	}
}

func TestDocumentMovedKeepsChildMembershipCopies(t *testing.T) {
	f := setup(t)
	group := f.group(t, "Team")
	d := f.doc(t, f.open, f.admin, "Document", nil)
	child := f.doc(t, nil, f.admin, "Child", map[string]any{"parentDocumentId": d.Id})
	grandChild := f.doc(t, nil, f.admin, "Grandchild", map[string]any{"parentDocumentId": child.Id})
	own := f.grant(t, child, f.other, group)

	f.moved(t, "documents.move", d)
	f.expectSources(t, grandChild, f.other, group, &own)
}

func TestDocumentMovedAppliesParentAndOwnMemberships(t *testing.T) {
	f := setup(t)
	group, group2 := f.group(t, "Team"), f.group(t, "Other team")
	newParent := f.doc(t, f.open, f.admin, "New parent", nil)
	d := f.doc(t, f.open, f.admin, "Document", nil)
	child := f.doc(t, nil, f.admin, "Child", map[string]any{"parentDocumentId": d.Id})
	own := f.grant(t, d, f.other, group)
	parent := f.grant(t, newParent, f.viewer, group2)

	f.reparent(t, d, newParent.Id)
	f.moved(t, "documents.move", d)
	for _, c := range []*core.Record{d, child} {
		f.expectSources(t, c, f.viewer, group2, &parent)
	}
	f.expectSources(t, child, f.other, group, &own)
}

func TestDocumentMovedSkipsDrafts(t *testing.T) {
	f := setup(t)
	group := f.group(t, "Team")
	top := f.doc(t, f.open, f.admin, "Top", nil)
	source := f.grant(t, top, f.other, group)
	moved := f.doc(t, f.open, f.admin, "Moved", map[string]any{"parentDocumentId": top.Id})
	published := f.doc(t, f.open, f.admin, "Published", map[string]any{"parentDocumentId": moved.Id})
	draft := f.doc(t, f.open, f.admin, "Draft", map[string]any{"parentDocumentId": moved.Id, "publishedAt": ""})
	underDraft := f.doc(t, f.open, f.admin, "Under draft", map[string]any{"parentDocumentId": draft.Id})

	f.moved(t, "documents.move", moved)
	for _, d := range []*core.Record{moved, published} {
		f.expectSources(t, d, f.other, group, &source)
	}
	for _, d := range []*core.Record{draft, underDraft} {
		f.expectSources(t, d, f.other, group, nil)
	}
}

// A moved draft is not shared through its new parent, as a membership
// grants read on a draft. It gets the parent's memberships once published.
func TestDocumentMovedSkipsMovedDraft(t *testing.T) {
	f := setup(t)
	group := f.group(t, "Team")
	top := f.doc(t, f.open, f.admin, "Top", nil)
	f.grant(t, top, f.other, group)
	draft := f.doc(t, f.open, f.admin, "Draft", map[string]any{"publishedAt": ""})
	underDraft := f.doc(t, f.open, f.admin, "Under draft", map[string]any{"parentDocumentId": draft.Id})

	f.reparent(t, draft, top.Id)
	f.moved(t, "documents.move", draft)
	for _, d := range []*core.Record{draft, underDraft} {
		f.expectSources(t, d, f.other, group, nil)
	}
}

func TestDocumentMovedOnRestore(t *testing.T) {
	for _, name := range []string{"documents.restore", "documents.unarchive"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			group := f.group(t, "Team")
			parent := f.doc(t, f.open, f.admin, "Parent", nil)
			child := f.doc(t, f.open, f.admin, "Child", map[string]any{"parentDocumentId": parent.Id})
			source := f.grant(t, parent, f.other, group)
			f.expectSources(t, child, f.other, group, &source)

			// The restore placed the document at the collection root.
			f.reparent(t, child, "")
			f.moved(t, name, child)
			f.expectSources(t, child, f.other, group, nil)
		})
	}
}

// Go-only: a move that keeps the parent, such as a reorder, rebuilds no
// copies. The revoked copy stays revoked, which a rebuild would undo.
func TestDocumentMovedSkipsReorder(t *testing.T) {
	f := setup(t)
	group := f.group(t, "Team")
	top := f.doc(t, f.open, f.admin, "Top", nil)
	child := f.doc(t, nil, f.admin, "Child", map[string]any{"parentDocumentId": top.Id})
	f.grant(t, top, f.other, group)
	f.revoke(t, child, f.other, group)

	for _, changes := range []*events.Changes{nil, {Attributes: map[string]any{"lastModifiedById": f.admin.Id}}} {
		if err := documents.DocumentMoved(context.Background(), f.app, events.Event{Name: "documents.move", DocumentID: child.Id, Changes: changes}); err != nil {
			t.Fatal(err)
		}
		f.expectSources(t, child, f.other, group, nil)
	}

	// Nor is a job queued for one.
	q := jobs.New(f.app, jobs.Config{})
	documents.RegisterTasks(q)
	for _, ev := range []events.Event{
		{Name: "documents.move", DocumentID: child.Id},
		{Name: "documents.move", DocumentID: child.Id, Changes: &events.Changes{Attributes: map[string]any{"parentDocumentId": top.Id}}},
		{Name: "documents.restore", DocumentID: child.Id},
	} {
		if err := q.Publish(f.app, ev); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.count(t, jobs.Collection, dbx.HashExp{"name": "DocumentMovedProcessor"}); n != 2 {
		t.Fatalf("expected jobs for the new parent and the restore only, got %d", n)
	}
}

// Go-only: documents.move's event lists the new parent in its changeset,
// and leaves it out for a reorder, which is what the processor checks.
func TestDocumentMoveEventChanges(t *testing.T) {
	f := setup(t)
	top := f.doc(t, f.open, f.admin, "Top", nil)
	other := f.doc(t, f.open, f.admin, "Other", nil)
	child := f.doc(t, f.open, f.admin, "Child", map[string]any{"parentDocumentId": top.Id})
	f.setStructure(t, f.open, top, other)

	lastMove := func() map[string]any {
		var evs []*core.Record
		if err := f.app.RecordQuery("events").AndWhere(dbx.HashExp{"name": "documents.move", "documentId": child.Id}).OrderBy("createdAt DESC", "rowid DESC").Limit(1).All(&evs); err != nil || len(evs) != 1 {
			t.Fatalf("expected a documents.move event: %v", err)
		}
		changes := map[string]any{}
		_ = evs[0].UnmarshalJSONField("changes", &changes)
		attributes, _ := changes["attributes"].(map[string]any)
		return attributes
	}
	f.as(t, f.admin).Post("/api/documents.move", map[string]any{"id": child.Id, "collectionId": f.open.Id, "parentDocumentId": other.Id}).Expect(t, 200)
	if got := lastMove(); got["parentDocumentId"] != other.Id {
		t.Fatalf("expected the new parent in the changeset, got %v", got)
	}
	f.as(t, f.admin).Post("/api/documents.move", map[string]any{"id": child.Id, "collectionId": f.open.Id, "parentDocumentId": other.Id, "index": 0}).Expect(t, 200)
	if _, ok := lastMove()["parentDocumentId"]; ok {
		t.Fatal("expected no parent change for a reorder")
	}

}
