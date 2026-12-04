package documents

// These tests port the documentStructure cases of
// server/models/Collection.test.ts: getDocumentTree, #addDocumentToStructure,
// #updateDocument and #removeDocument. The rest of that file is ported in
// internal/collections (model_node_test.go).

import (
	"context"
	"maps"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// structureFixture is an exportFixture whose documents run the Document
// model's hooks, which keep their collection's documentStructure.
func newStructureFixture(t *testing.T) *exportFixture {
	f := newExportFixture(t)
	bindHooks(f.app, f.deps)
	return f
}

// child creates a published document in c under parent ("" for none), with
// extra columns.
func (f *exportFixture) child(t *testing.T, c *core.Record, parent, title string, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"parentDocumentId": parent}
	maps.Copy(data, extra)
	return testutil.Document(t, f.app, c, f.user, title, data)
}

// addToStructure is Collection.addDocumentToStructure as publish, move and
// restoreTo run it: a document already in the structure stays where it is;
// otherwise its node (json when it is given) goes under its parent at index,
// or last when index is nil. A plain append runs AppendToStructure, so the
// cases without options test the server's code rather than this helper.
func (f *exportFixture) addToStructure(t *testing.T, c, d *core.Record, index *int, includeArchived bool, json *Node) *core.Record {
	t.Helper()
	c = f.reload(t, c)
	if index == nil && !includeArchived && json == nil {
		if err := AppendToStructure(f.app, c, []*core.Record{d}); err != nil {
			t.Fatal(err)
		}
		if err := saveStructure(context.Background(), f.app, c, Structure(c)); err != nil {
			t.Fatal(err)
		}
		return f.reload(t, c)
	}
	nodes := Structure(c)
	if findNode(nodes, d.Id) == nil {
		var node Node
		if json != nil {
			node = *json
		} else {
			var err error
			if node, err = navigationNode(f.app, d, includeArchived); err != nil {
				t.Fatal(err)
			}
		}
		if err := saveStructure(context.Background(), f.app, c, insertNode(nodes, d.GetString("parentDocumentId"), node, index)); err != nil {
			t.Fatal(err)
		}
	}
	return f.reload(t, c)
}

// deleteDocument is Collection.deleteDocument, which documents.delete runs.
func (f *exportFixture) deleteDocument(t *testing.T, d *core.Record) {
	t.Helper()
	err := f.app.RunInTransaction(func(tx core.App) error {
		r, err := taskRequest(context.Background(), tx, f.user.Id, testIP, false)
		if err != nil {
			return err
		}
		return destroy(r, tx, &policy.Document{Record: f.reload(t, d)})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *exportFixture) liveIn(t *testing.T, c *core.Record) int {
	return testutil.Count(t, f.app, documentsName, dbx.HashExp{"outlineCollectionId": c.Id, "deletedAt": ""})
}

func TestNodeCollectionDocumentTree(t *testing.T) {
	t.Parallel()
	f := newStructureFixture(t)

	t.Run("should return document tree", func(t *testing.T) {
		c := f.collection(t, "Tree")
		d := f.child(t, c, "", "Doc", nil)
		got := findNode(Structure(f.reload(t, c)), d.Id)
		if got == nil || got.ID != d.Id || got.URL != urls.DocumentPath("Doc", d.GetString("urlId")) || len(got.Children) != 0 {
			t.Fatalf("tree %+v", got)
		}
	})

	t.Run("should return nested documents in tree", func(t *testing.T) {
		c := f.collection(t, "Nested tree")
		parent := f.child(t, c, "", "Parent", nil)
		d := f.child(t, c, parent.Id, "Child", nil)
		nodes := Structure(f.reload(t, c))
		if got := findNode(nodes, parent.Id); got == nil || len(got.Children) != 1 || got.Children[0].ID != d.Id {
			t.Fatalf("parent tree %+v", got)
		}
		if got := findNode(nodes, d.Id); got == nil || got.ID != d.Id {
			t.Fatalf("child tree %+v", got)
		}
	})
}

func TestNodeCollectionAddDocumentToStructure(t *testing.T) {
	t.Parallel()
	f := newStructureFixture(t)

	t.Run("should add as last element without index", func(t *testing.T) {
		c, other := f.collection(t, "Target"), f.collection(t, "Source")
		d := f.child(t, other, "", "New end node", nil)
		c = f.addToStructure(t, c, d, nil, false, nil)
		if nodes := Structure(c); len(nodes) != 1 || nodes[0].ID != d.Id {
			t.Fatalf("structure %+v", nodes)
		}

		// should not append multiple times
		c = f.addToStructure(t, c, d, nil, false, nil)
		if nodes := Structure(c); len(nodes) != 1 {
			t.Fatalf("structure %+v", nodes)
		}
	})

	t.Run("should add with an index", func(t *testing.T) {
		c, other := f.collection(t, "Indexed"), f.collection(t, "Source")
		d := f.child(t, other, "", "New end node", nil)
		if nodes := Structure(f.addToStructure(t, c, d, new(1), false, nil)); len(nodes) != 1 || nodes[0].ID != d.Id {
			t.Fatalf("structure %+v", nodes)
		}
	})

	t.Run("should add as a child if with parent", func(t *testing.T) {
		c, other := f.collection(t, "Parented"), f.collection(t, "Source")
		parent := f.child(t, c, "", "Parent", nil)
		d := f.child(t, other, parent.Id, "New end node", nil)
		nodes := Structure(f.addToStructure(t, c, d, new(1), false, nil))
		if len(nodes) != 1 || nodes[0].ID != parent.Id || len(nodes[0].Children) != 1 || nodes[0].Children[0].ID != d.Id {
			t.Fatalf("structure %+v", nodes)
		}
	})

	t.Run("should add as a child if with parent with index", func(t *testing.T) {
		c, other := f.collection(t, "Parented with index"), f.collection(t, "Source")
		parent := f.child(t, c, "", "Parent", nil)
		first := f.child(t, other, parent.Id, "node", nil)
		second := f.child(t, other, parent.Id, "New start node", nil)
		f.addToStructure(t, c, first, nil, false, nil)
		nodes := Structure(f.addToStructure(t, c, second, new(0), false, nil))
		if len(nodes) != 1 || nodes[0].ID != parent.Id || len(nodes[0].Children) != 2 || nodes[0].Children[0].ID != second.Id {
			t.Fatalf("structure %+v", nodes)
		}
	})

	t.Run("should add the document along with its nested document(s)", func(t *testing.T) {
		c, other := f.collection(t, "With children"), f.collection(t, "Source")
		d := f.child(t, other, "", "New doc", nil)
		nested := f.child(t, other, d.Id, "Nested doc", nil)
		if nodes := Structure(f.reload(t, c)); len(nodes) != 0 {
			t.Fatalf("structure %+v", nodes)
		}
		nodes := Structure(f.addToStructure(t, c, d, nil, false, nil))
		if len(nodes) != 1 || nodes[0].ID != d.Id || len(nodes[0].Children) != 1 || nodes[0].Children[0].ID != nested.Id {
			t.Fatalf("structure %+v", nodes)
		}
	})

	t.Run("should add the document along with its archived nested document(s)", func(t *testing.T) {
		c, other := f.collection(t, "With archived children"), f.collection(t, "Source")
		d := f.child(t, other, "", "New doc", nil)
		nested := f.child(t, other, d.Id, "Nested doc", map[string]any{"archivedAt": types.NowDateTime()})
		nodes := Structure(f.addToStructure(t, c, d, nil, true, nil))
		if len(nodes) != 1 || nodes[0].ID != d.Id || len(nodes[0].Children) != 1 || nodes[0].Children[0].ID != nested.Id {
			t.Fatalf("structure %+v", nodes)
		}
	})

	t.Run("options: documentJson should append supplied json over document's own", func(t *testing.T) {
		c, other := f.collection(t, "From json"), f.collection(t, "Source")
		d := f.child(t, other, "", "New end node", nil)
		id := uuid.NewString()
		json := Node{ID: id, Title: "Parent", URL: "parent", Children: []Node{{ID: id, Title: "Totally fake", URL: "totally-fake", Children: []Node{}}}}
		nodes := Structure(f.addToStructure(t, c, d, nil, false, &json))
		if len(nodes) != 1 || len(nodes[0].Children) != 1 || nodes[0].Children[0].ID != id {
			t.Fatalf("structure %+v", nodes)
		}
	})
}

// TestNodeCollectionUpdateDocument ports describe("#updateDocument"): the
// Document model's save hook runs Collection.updateDocument here.
func TestNodeCollectionUpdateDocument(t *testing.T) {
	t.Parallel()
	f := newStructureFixture(t)

	t.Run("should update root document's data", func(t *testing.T) {
		c := f.collection(t, "Root")
		d := f.child(t, c, "", "Doc", nil)
		f.set(t, d, "title", "Updated title")
		if nodes := Structure(f.reload(t, c)); len(nodes) != 1 || nodes[0].Title != "Updated title" {
			t.Fatalf("structure %+v", nodes)
		}
	})

	t.Run("should update child document's data", func(t *testing.T) {
		c := f.collection(t, "Child")
		parent := f.child(t, c, "", "Doc", nil)
		d := f.child(t, c, parent.Id, "Child document", nil)
		f.set(t, d, "title", "Updated title")
		if nodes := Structure(f.reload(t, c)); len(nodes) != 1 || len(nodes[0].Children) != 1 || nodes[0].Children[0].Title != "Updated title" {
			t.Fatalf("structure %+v", nodes)
		}
	})
}

// TestNodeCollectionRemoveDocument ports describe("#removeDocument").
func TestNodeCollectionRemoveDocument(t *testing.T) {
	t.Parallel()
	f := newStructureFixture(t)

	t.Run("should save if removing", func(t *testing.T) {
		c := f.collection(t, "Save")
		d := f.child(t, c, "", "Doc", nil)
		f.deleteDocument(t, d)
		if nodes := Structure(f.reload(t, c)); len(nodes) != 0 {
			t.Fatalf("expected the structure to be saved without the document, got %+v", nodes)
		}
	})

	t.Run("should remove documents from root", func(t *testing.T) {
		c := f.collection(t, "Root")
		d := f.child(t, c, "", "Doc", nil)
		f.deleteDocument(t, d)
		if nodes := Structure(f.reload(t, c)); len(nodes) != 0 || f.liveIn(t, c) != 0 {
			t.Fatalf("structure %+v, %d documents left", nodes, f.liveIn(t, c))
		}
	})

	t.Run("should remove a document with child documents", func(t *testing.T) {
		c := f.collection(t, "Children")
		d := f.child(t, c, "", "Doc", nil)
		f.child(t, c, d.Id, "Child document", nil)
		if nodes := Structure(f.reload(t, c)); len(nodes) != 1 || len(nodes[0].Children) != 1 {
			t.Fatalf("structure %+v", nodes)
		}
		f.deleteDocument(t, d)
		if nodes := Structure(f.reload(t, c)); len(nodes) != 0 || f.liveIn(t, c) != 0 {
			t.Fatalf("structure %+v, %d documents left", nodes, f.liveIn(t, c))
		}
	})

	t.Run("should remove a document with deeply nested child documents", func(t *testing.T) {
		c := f.collection(t, "Deep")
		d := f.child(t, c, "", "Doc", nil)
		parent := d.Id
		for range 5 {
			parent = f.child(t, c, parent, "Child document", nil).Id
		}
		f.deleteDocument(t, d)
		if nodes := Structure(f.reload(t, c)); len(nodes) != 0 || f.liveIn(t, c) != 0 {
			t.Fatalf("structure %+v, %d documents left", nodes, f.liveIn(t, c))
		}
	})

	t.Run("should remove a child document", func(t *testing.T) {
		c := f.collection(t, "Child")
		d := f.child(t, c, "", "Doc", nil)
		child := f.child(t, c, d.Id, "Child document", nil)
		if nodes := Structure(f.reload(t, c)); len(nodes) != 1 || len(nodes[0].Children) != 1 {
			t.Fatalf("structure %+v", nodes)
		}
		f.deleteDocument(t, child)
		if nodes := Structure(f.reload(t, c)); len(nodes) != 1 || len(nodes[0].Children) != 0 || f.liveIn(t, c) != 1 {
			t.Fatalf("structure %+v, %d documents left", nodes, f.liveIn(t, c))
		}
	})
}
