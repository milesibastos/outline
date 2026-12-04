package documents

import (
	"context"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Node is a NavigationNode of a collection's documentStructure: a published
// document that is not archived, with its children.
type Node struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	URL      string  `json:"url"`
	Icon     *string `json:"icon,omitempty"`
	Color    *string `json:"color,omitempty"`
	Children []Node  `json:"children"`
}

// shallowNode is Document.toShallowNavigationNode.
func shallowNode(d *core.Record, children []Node) Node {
	if children == nil {
		children = []Node{}
	}
	n := Node{ID: d.Id, Title: d.GetString("title"), URL: urls.DocumentPath(d.GetString("title"), d.GetString("urlId")), Children: children}
	if v := d.GetString("icon"); v != "" {
		n.Icon = &v
	}
	if v := d.GetString("color"); v != "" {
		n.Color = &v
	}
	return n
}

// navigationNode is Document.toNavigationNode: the document with its
// published descendants that are not deleted, loaded one level at a time.
// Archived descendants are included with includeArchived.
func navigationNode(app core.App, d *core.Record, includeArchived bool) (Node, error) {
	type row struct {
		ID, Title, URLID, Icon, Color, Parent string
	}
	byParent := map[string][]row{}
	visited := map[string]bool{d.Id: true}
	for parents := []string{d.Id}; len(parents) > 0; {
		var rows []row
		q := app.DB().Select("id", "title", "urlId AS urlid", "icon", "color", "parentDocumentId AS parent").
			From(documentsName).
			Where(dbx.HashExp{"teamId": d.GetString("teamId"), "deletedAt": ""}).
			AndWhere(dbx.In("parentDocumentId", list.ToInterfaceSlice(parents)...)).
			AndWhere(isPublished).
			OrderBy("createdAt ASC")
		if !includeArchived {
			q.AndWhere(dbx.HashExp{"archivedAt": ""})
		}
		if err := q.All(&rows); err != nil {
			return Node{}, err
		}
		parents = nil
		for _, c := range rows {
			if !visited[c.ID] {
				visited[c.ID] = true
				byParent[c.Parent] = append(byParent[c.Parent], c)
				parents = append(parents, c.ID)
			}
		}
	}
	var build func(id string) []Node
	build = func(id string) []Node {
		children := make([]Node, 0, len(byParent[id]))
		for _, c := range byParent[id] {
			n := Node{ID: c.ID, Title: c.Title, URL: urls.DocumentPath(c.Title, c.URLID), Children: build(c.ID)}
			if c.Icon != "" {
				n.Icon = &c.Icon
			}
			if c.Color != "" {
				n.Color = &c.Color
			}
			children = append(children, n)
		}
		return children
	}
	return shallowNode(d, build(d.Id)), nil
}

// Structure is Collection.documentStructure: the collection's document tree.
func Structure(c *core.Record) []Node {
	var nodes []Node
	_ = c.UnmarshalJSONField("documentStructure", &nodes)
	return nodes
}

// saveStructure stores the collection's documentStructure, without an
// event, as Collection.save({ fields: ["documentStructure"] }).
func saveStructure(ctx context.Context, app core.App, c *core.Record, nodes []Node) error {
	if nodes == nil {
		nodes = []Node{}
	}
	c.Set("documentStructure", nodes)
	return app.WithContext(reqctx.WithoutEvent(ctx)).Save(c)
}

// AppendToStructure is Collection.addDocumentToStructure with insertOrder
// "append" for each of docs in turn, without saving c: a document, with its
// published subtree, goes last at the root of c's structure, or under its
// parent. Documents already in the structure are left where they are.
func AppendToStructure(app core.App, c *core.Record, docs []*core.Record) error {
	nodes := Structure(c)
	for _, d := range docs {
		if findNode(nodes, d.Id) != nil {
			continue
		}
		node, err := navigationNode(app, d, false)
		if err != nil {
			return err
		}
		nodes = insertNode(nodes, d.GetString("parentDocumentId"), node, nil)
	}
	if nodes == nil {
		nodes = []Node{}
	}
	c.Set("documentStructure", nodes)
	return nil
}

// findNode returns the node of a document in the structure, or nil
// (Collection.getDocumentTree).
func findNode(nodes []Node, id string) *Node {
	for i := range nodes {
		if nodes[i].ID == id {
			return &nodes[i]
		}
		if found := findNode(nodes[i].Children, id); found != nil {
			return found
		}
	}
	return nil
}

// replaceNode is Collection.updateDocument: the document's node takes its
// current title, url, icon and color, keeping its children. It reports
// whether the document was in the structure.
func replaceNode(nodes []Node, d *core.Record) bool {
	n := findNode(nodes, d.Id)
	if n == nil {
		return false
	}
	*n = shallowNode(d, n.Children)
	return true
}

// removeNode is Collection.removeDocumentInStructure without the save: it
// returns the structure without the document, and the node removed with
// its index among its siblings.
func removeNode(nodes []Node, id string) ([]Node, *Node, int) {
	for i := range nodes {
		if nodes[i].ID == id {
			removed := nodes[i]
			return slices.Delete(nodes, i, i+1), &removed, i
		}
		children, removed, index := removeNode(nodes[i].Children, id)
		if removed != nil {
			nodes[i].Children = children
			return nodes, removed, index
		}
	}
	return nodes, nil, 0
}

// sortByStructure is DocumentHelper.sortDocumentsByStructure: docs in the
// order of nodes, those not in nodes last, in their order.
func sortByStructure(docs []*core.Record, nodes []Node) {
	order := make(map[string]int, len(nodes))
	for i, n := range nodes {
		order[n.ID] = i
	}
	position := func(d *core.Record) int {
		if i, ok := order[d.Id]; ok {
			return i
		}
		return len(nodes)
	}
	slices.SortStableFunc(docs, func(a, b *core.Record) int { return position(a) - position(b) })
}

// insertNode is the placement of Collection.addDocumentToStructure: node
// goes under parentID, or at the root when parentID is empty, at index, or
// appended when index is nil. As in Outline, a node whose parent is not in
// the structure is left out.
func insertNode(nodes []Node, parentID string, node Node, index *int) []Node {
	place := func(siblings []Node) []Node {
		at := len(siblings)
		if index != nil {
			at = min(max(*index, 0), len(siblings))
		}
		return slices.Insert(siblings, at, node)
	}
	if parentID == "" {
		return place(nodes)
	}
	if parent := findNode(nodes, parentID); parent != nil {
		parent.Children = place(parent.Children)
	}
	return nodes
}

// childDocumentIDs is Document.findAllChildDocumentIds: the ids of the
// document's live descendants, breadth-first, matching where (raw SQL on
// the documents table, or empty) at every level.
func childDocumentIDs(app core.App, id, where string) ([]string, error) {
	filter := "documents.deletedAt = ''"
	if where != "" {
		filter += " AND (" + where + ")"
	}
	var ids []string
	err := app.DB().NewQuery(`
		WITH RECURSIVE children AS (
			SELECT documents.id, 1 AS depth FROM documents
			WHERE documents.parentDocumentId = {:parent} AND ` + filter + `
			UNION ALL
			SELECT documents.id, children.depth + 1 FROM documents
			INNER JOIN children ON documents.parentDocumentId = children.id
			WHERE ` + filter + `
		)
		SELECT id FROM children ORDER BY depth`).Bind(dbx.Params{"parent": id}).Column(&ids)
	return ids, err
}

// isDescendant reports whether the document is an ancestor of id, walking
// up from id.
func isDescendant(app core.App, documentID, id string) (bool, error) {
	var found []string
	err := app.DB().NewQuery(`
		WITH RECURSIVE ancestors AS (
			SELECT id, parentDocumentId FROM documents WHERE id = {:id}
			UNION
			SELECT documents.id, documents.parentDocumentId FROM documents
			INNER JOIN ancestors ON documents.id = ancestors.parentDocumentId
		)
		SELECT id FROM ancestors WHERE id = {:document} LIMIT 1`).
		Bind(dbx.Params{"id": id, "document": documentID}).Column(&found)
	return len(found) > 0, err
}
