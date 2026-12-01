package documents

import (
	"context"
	"slices"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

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
// published descendants, loaded one level at a time. Archived descendants
// are included with includeArchived.
func navigationNode(app core.App, d *core.Record, includeArchived bool) (Node, error) {
	root := shallowNode(d, nil)
	// Nodes are filled through pointers into a map, then copied into the
	// tree bottom-up, as Node holds its children by value.
	type entry struct {
		node   Node
		parent string
	}
	visited := map[string]bool{d.Id: true}
	var order []string
	entries := map[string]*entry{}
	parents := []string{d.Id}
	for len(parents) > 0 {
		var children []*core.Record
		q := app.RecordQuery(documentsName).
			AndWhere(dbx.HashExp{"teamId": d.GetString("teamId")}).
			AndWhere(dbx.In("parentDocumentId", list.ToInterfaceSlice(parents)...)).
			AndWhere(isPublished).
			OrderBy("createdAt ASC")
		if !includeArchived {
			q.AndWhere(dbx.HashExp{"archivedAt": ""})
		}
		if err := q.All(&children); err != nil {
			return root, err
		}
		parents = nil
		for _, c := range children {
			if visited[c.Id] {
				continue
			}
			visited[c.Id] = true
			entries[c.Id] = &entry{node: shallowNode(c, nil), parent: c.GetString("parentDocumentId")}
			order = append(order, c.Id)
			parents = append(parents, c.Id)
		}
	}
	// Deepest first, so each child is complete when it joins its parent.
	for i := len(order) - 1; i >= 0; i-- {
		e := entries[order[i]]
		if p, ok := entries[e.parent]; ok {
			p.node.Children = append([]Node{e.node}, p.node.Children...)
		} else {
			root.Children = append([]Node{e.node}, root.Children...)
		}
	}
	return root, nil
}

// structureOf returns the collection's documentStructure.
func structureOf(c *core.Record) []Node {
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
	return app.SaveWithContext(reqctx.WithoutEvent(ctx), c)
}

// containsNode reports whether a node of the structure has the id
// (Collection.getDocumentTree is not null).
func containsNode(nodes []Node, id string) bool {
	for _, n := range nodes {
		if n.ID == id || containsNode(n.Children, id) {
			return true
		}
	}
	return false
}

// removeNode is Collection.removeDocumentInStructure without the save: it
// returns the structure without the document, and the node removed with
// its index among its siblings.
func removeNode(nodes []Node, id string) ([]Node, *Node, int) {
	var removed *Node
	index := 0
	var walk func(nodes []Node) []Node
	walk = func(nodes []Node) []Node {
		out := make([]Node, 0, len(nodes))
		for i, n := range nodes {
			n.Children = walk(n.Children)
			if n.ID == id {
				if removed == nil {
					removed, index = &n, i
				}
				continue
			}
			out = append(out, n)
		}
		return out
	}
	return walk(nodes), removed, index
}

// insertNode is the placement of Collection.addDocumentToStructure: node
// goes under parentID, or at the root when parentID is empty, at index, or
// appended when index is nil.
func insertNode(nodes []Node, parentID string, node Node, index *int) []Node {
	place := func(siblings []Node) []Node {
		at := len(siblings)
		if index != nil {
			at = min(max(*index, 0), len(siblings))
		}
		return slices.Insert(slices.Clone(siblings), at, node)
	}
	if parentID == "" {
		return place(nodes)
	}
	var walk func(nodes []Node) []Node
	walk = func(nodes []Node) []Node {
		out := slices.Clone(nodes)
		for i := range out {
			if out[i].ID == parentID {
				out[i].Children = place(out[i].Children)
			} else {
				out[i].Children = walk(out[i].Children)
			}
		}
		return out
	}
	return walk(nodes)
}

// replaceNode is Collection.updateDocument: the document's node takes its
// current title, url, icon and color, keeping its children.
func replaceNode(nodes []Node, d *core.Record) []Node {
	out := slices.Clone(nodes)
	for i := range out {
		if out[i].ID == d.Id {
			out[i] = shallowNode(d, out[i].Children)
		} else {
			out[i].Children = replaceNode(out[i].Children, d)
		}
	}
	return out
}

// childDocumentIDs is Document.findAllChildDocumentIds: the ids of the
// document's descendants, breadth-first, matching where (raw SQL on the
// documents table, or empty). Deleted descendants are left out unless
// withDeleted.
func childDocumentIDs(app core.App, id, where string, withDeleted bool) ([]string, error) {
	conds := []string{}
	if !withDeleted {
		conds = append(conds, "documents.deletedAt = ''")
	}
	if where != "" {
		conds = append(conds, where)
	}
	filter := ""
	if len(conds) > 0 {
		filter = strings.Join(conds, " AND ")
	}
	anchor, recursive := "", ""
	if filter != "" {
		anchor, recursive = " AND ("+filter+")", " WHERE ("+filter+")"
	}
	var ids []string
	err := app.DB().NewQuery(`
		WITH RECURSIVE children AS (
			SELECT documents.id, 1 AS depth FROM documents
			WHERE documents.parentDocumentId = {:parent}` + anchor + `
			UNION ALL
			SELECT documents.id, children.depth + 1 FROM documents
			INNER JOIN children ON documents.parentDocumentId = children.id` + recursive + `
		)
		SELECT id FROM children ORDER BY depth`).Bind(dbx.Params{"parent": id}).Column(&ids)
	return ids, err
}
