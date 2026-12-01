package documents_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// tree returns the collection's documentStructure as stored.
func (f *fixture) tree(t *testing.T, c *core.Record) []documents.Node {
	t.Helper()
	fresh := f.find(t, "collections", c.Id)
	var nodes []documents.Node
	if err := fresh.UnmarshalJSONField("documentStructure", &nodes); err != nil {
		t.Fatal(err)
	}
	return nodes
}

func ids(nodes []documents.Node) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.ID
	}
	return out
}

func (f *fixture) events(t *testing.T, name, documentID string) int {
	t.Helper()
	n, err := f.app.CountRecords("events", dbx.HashExp{"name": name, "documentId": documentID})
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func TestHooks(t *testing.T) {
	f := setup(t)
	a := f.doc(t, f.open, f.member, "Alpha", map[string]any{"urlId": ""})
	b := f.doc(t, f.open, f.member, "Beta", nil)
	child := f.doc(t, f.open, f.member, "Child", map[string]any{"parentDocumentId": a.Id})
	f.doc(t, f.open, f.member, "Draft", map[string]any{"publishedAt": ""})

	if a.GetString("urlId") == "" || a.GetInt("revisionCount") != 1 || !slices.Equal(a.GetStringSlice("collaboratorIds"), []string{f.member.Id}) {
		t.Fatalf("unexpected new document %v", a.PublicExport())
	}
	// New published documents go first, children under their parent, and
	// drafts stay out.
	nodes := f.tree(t, f.open)
	if !slices.Equal(ids(nodes), []string{b.Id, a.Id}) || !slices.Equal(ids(nodes[1].Children), []string{child.Id}) {
		t.Fatalf("unexpected structure %+v", nodes)
	}

	// A new title reaches the structure and previousTitles.
	a = f.find(t, "documents", a.Id)
	a.Set("title", "Alpha 2")
	a.Set("lastModifiedById", f.other.Id)
	if err := f.app.Save(a); err != nil {
		t.Fatal(err)
	}
	if got := f.tree(t, f.open)[1]; got.Title != "Alpha 2" || len(got.Children) != 1 {
		t.Fatalf("structure not updated: %+v", got)
	}
	a = f.find(t, "documents", a.Id)
	if !slices.Equal(a.GetStringSlice("previousTitles"), []string{"Alpha"}) || a.GetInt("revisionCount") != 2 ||
		!slices.Equal(a.GetStringSlice("collaboratorIds"), []string{f.member.Id, f.other.Id}) {
		t.Fatalf("unexpected updated document %v", a.PublicExport())
	}

	// A document cannot be nested inside its own descendant.
	a.Set("parentDocumentId", child.Id)
	if err := f.app.Save(a); err == nil {
		t.Fatal("expected nesting a document in its child to fail")
	}
}

func TestArchiveAndRestore(t *testing.T) {
	f := setup(t)
	parent := f.doc(t, f.open, f.member, "Parent", nil)
	child := f.doc(t, f.open, f.member, "Child", map[string]any{"parentDocumentId": parent.Id})
	other := f.doc(t, f.open, f.member, "Other", nil)

	member := f.as(t, f.member)
	f.as(t, f.viewer).Post("/api/documents.archive", map[string]any{"id": parent.Id}).Expect(t, http.StatusForbidden)
	data := member.Post("/api/documents.archive", map[string]any{"id": parent.Id, "reason": "Outdated"}).Expect(t, http.StatusOK).Data()
	if data["archivedAt"] == nil {
		t.Fatalf("expected an archived document, got %v", data)
	}
	if got := ids(f.tree(t, f.open)); !slices.Equal(got, []string{other.Id}) {
		t.Fatalf("archived documents should leave the structure: %v", got)
	}
	if f.find(t, "documents", child.Id).GetString("archivedAt") == "" {
		t.Fatal("expected the child to be archived")
	}
	if f.events(t, "documents.archive", parent.Id) != 1 {
		t.Fatal("expected a documents.archive event")
	}

	member.Post("/api/documents.restore", map[string]any{"id": parent.Id}).Expect(t, http.StatusOK)
	nodes := f.tree(t, f.open)
	if !slices.Contains(ids(nodes), parent.Id) {
		t.Fatalf("expected the document back in the structure: %+v", nodes)
	}
	for _, n := range nodes {
		if n.ID == parent.Id && !slices.Equal(ids(n.Children), []string{child.Id}) {
			t.Fatalf("expected the child under its parent: %+v", n)
		}
	}
	if f.find(t, "documents", child.Id).GetString("archivedAt") != "" || f.events(t, "documents.unarchive", parent.Id) != 1 {
		t.Fatal("expected the child restored and a documents.unarchive event")
	}

	// An active document restores revisions only.
	member.Post("/api/documents.restore", map[string]any{"id": parent.Id}).Expect(t, http.StatusBadRequest)
}

func TestDeleteAndRestore(t *testing.T) {
	f := setup(t)
	parent := f.doc(t, f.open, f.member, "Parent", nil)
	child := f.doc(t, f.open, f.member, "Child", map[string]any{"parentDocumentId": parent.Id})
	testutil.Save(t, f.app, "pins", map[string]any{"documentId": child.Id, "outlineCollectionId": f.open.Id, "teamId": f.team.Id, "createdById": f.member.Id, "index": "a"})

	member := f.as(t, f.member)
	member.Post("/api/documents.delete", map[string]any{"id": parent.Id}).Expect(t, http.StatusOK)
	for _, id := range []string{parent.Id, child.Id} {
		if d := f.find(t, "documents", id); d.GetString("deletedAt") == "" || d.GetString("deletedById") != f.member.Id {
			t.Fatalf("expected %s deleted by the member", d.GetString("title"))
		}
	}
	if n, _ := f.app.CountRecords("pins"); n != 0 || len(f.tree(t, f.open)) != 0 {
		t.Fatal("expected the pins and the structure cleared")
	}
	if f.events(t, "documents.delete", parent.Id) != 1 {
		t.Fatal("expected a documents.delete event")
	}
	member.Post("/api/documents.info", map[string]any{"id": parent.Id}).Expect(t, http.StatusOK)
	member.Post("/api/documents.delete", map[string]any{"id": parent.Id, "permanent": true}).Expect(t, http.StatusBadRequest)

	member.Post("/api/documents.restore", map[string]any{"id": parent.Id}).Expect(t, http.StatusOK)
	if f.find(t, "documents", parent.Id).GetString("deletedAt") != "" || !slices.Equal(ids(f.tree(t, f.open)), []string{parent.Id}) {
		t.Fatal("expected the document restored to the structure")
	}
}

func TestUnpublish(t *testing.T) {
	f := setup(t)
	parent := f.doc(t, f.open, f.admin, "Parent", nil)
	f.doc(t, f.open, f.admin, "Child", map[string]any{"parentDocumentId": parent.Id})
	leaf := f.doc(t, f.open, f.admin, "Leaf", nil)
	share := testutil.Save(t, f.app, "shares", map[string]any{"documentId": leaf.Id, "teamId": f.team.Id, "userId": f.admin.Id, "published": true})

	member := f.as(t, f.member)
	member.Post("/api/documents.unpublish", map[string]any{"id": parent.Id}).Expect(t, http.StatusBadRequest)
	data := member.Post("/api/documents.unpublish", map[string]any{"id": leaf.Id, "detach": true}).Expect(t, http.StatusOK).Data()
	if data["publishedAt"] != nil || data["collectionId"] != nil || data["createdBy"].(map[string]any)["id"] != f.member.Id {
		t.Fatalf("expected a detached draft of the member, got %v", data)
	}
	if slices.Contains(ids(f.tree(t, f.open)), leaf.Id) || f.find(t, "shares", share.Id).GetBool("published") {
		t.Fatal("expected the draft out of the structure and its share unpublished")
	}
}

func TestMove(t *testing.T) {
	f := setup(t)
	a := f.doc(t, f.open, f.admin, "A", nil)
	b := f.doc(t, f.open, f.admin, "B", nil)
	c := f.doc(t, f.open, f.admin, "C", nil)
	child := f.doc(t, f.open, f.admin, "Child", map[string]any{"parentDocumentId": a.Id})
	// New documents go first: C, B, A.
	admin := f.as(t, f.admin)

	// Reordering within the collection.
	admin.Post("/api/documents.move", map[string]any{"id": c.Id, "collectionId": f.open.Id, "index": 3}).Expect(t, http.StatusOK)
	if got := ids(f.tree(t, f.open)); !slices.Equal(got, []string{b.Id, a.Id, c.Id}) {
		t.Fatalf("unexpected order %v", got)
	}

	// Nesting under another document, and not under its own child.
	admin.Post("/api/documents.move", map[string]any{"id": b.Id, "parentDocumentId": c.Id}).Expect(t, http.StatusOK)
	admin.Post("/api/documents.move", map[string]any{"id": a.Id, "parentDocumentId": child.Id}).Expect(t, http.StatusBadRequest)

	// Moving to another collection takes the subtree along.
	res := admin.Post("/api/documents.move", map[string]any{"id": a.Id, "collectionId": f.closed.Id}).Expect(t, http.StatusOK)
	moved := res.Data()["documents"].([]any)
	if len(moved) != 2 || len(res.JSON["policies"].([]any)) != 2 {
		t.Fatalf("expected the document and its child, got %v", res.JSON)
	}
	if f.find(t, "documents", child.Id).GetString("outlineCollectionId") != f.closed.Id {
		t.Fatal("expected the child in the new collection")
	}
	closed := f.tree(t, f.closed)
	if !slices.Equal(ids(closed), []string{a.Id}) || !slices.Equal(ids(closed[0].Children), []string{child.Id}) {
		t.Fatalf("unexpected new structure %+v", closed)
	}
	if slices.Contains(ids(f.tree(t, f.open)), a.Id) {
		t.Fatal("expected the document out of the old structure")
	}
	if f.events(t, "documents.move", a.Id) != 1 {
		t.Fatal("expected a documents.move event")
	}
	admin.Post("/api/documents.move", map[string]any{"id": a.Id}).Expect(t, http.StatusBadRequest)
}
