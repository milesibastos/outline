package shares

import (
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/natural"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// node is a NavigationNode of a shared tree: a collection's documentStructure
// with the collection at its root, or a document's subtree.
type node struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	URL      string  `json:"url"`
	Type     string  `json:"type,omitempty"`
	Icon     *string `json:"icon,omitempty"`
	Color    *string `json:"color,omitempty"`
	Children []*node `json:"children"`
}

// structure is the collection's documentStructure, empty rather than null
// for a collection without one (structureFor's documentStructure ?? []).
func structure(c *core.Record) []*node {
	var nodes []*node
	_ = c.UnmarshalJSONField("documentStructure", &nodes)
	if nodes == nil {
		nodes = []*node{}
	}
	return nodes
}

// collectionTree is Collection.toNavigationNode(structureFor(null)): the
// collection with its documents, sorted as the collection is.
func collectionTree(c *core.Record) *node {
	n := &node{
		ID:       c.Id,
		Title:    c.GetString("name"),
		URL:      urls.CollectionPath(c.GetString("name"), c.GetString("urlId")),
		Type:     "collection",
		Children: structure(c),
	}
	if v := c.GetString("icon"); v != "" {
		n.Icon = &v
	}
	if v := c.GetString("color"); v != "" {
		n.Color = &v
	}
	sortNodes(n.Children, c)
	return n
}

// documentTree is Collection.getDocumentTree: the document's node in the
// collection's structure with its children sorted, or nil for a document
// that is not in it, such as a draft.
func documentTree(c *core.Record, documentID string) *node {
	n := (&node{Children: structure(c)}).find(documentID)
	if n != nil {
		sortNodes(n.Children, c)
	}
	return n
}

// sortNodes is sortNavigationNodes with the collection's sort: nodes in
// index order are kept, others are naturally sorted at every level.
func sortNodes(nodes []*node, c *core.Record) {
	var sort struct{ Field, Direction string }
	_ = c.UnmarshalJSONField("sort", &sort)
	if sort.Field == "index" || sort.Field == "" {
		return
	}
	var walk func(nodes []*node)
	walk = func(nodes []*node) {
		slices.SortStableFunc(nodes, func(a, b *node) int {
			cmp := natural.Compare(a.Title, b.Title)
			if sort.Direction == "desc" {
				cmp = -cmp
			}
			return cmp
		})
		for _, n := range nodes {
			walk(n.Children)
		}
	}
	walk(nodes)
}

// find is the node with the id among n's descendants, or nil.
func (n *node) find(id string) *node {
	for _, c := range n.Children {
		if c.ID == id {
			return c
		}
		if found := c.find(id); found != nil {
			return found
		}
	}
	return nil
}

// ids are the ids of every node in the tree (getAllIdsInSharedTree).
func (n *node) ids() []string {
	if n == nil {
		return nil
	}
	out := []string{n.ID}
	for _, c := range n.Children {
		out = append(out, c.ids()...)
	}
	return out
}
