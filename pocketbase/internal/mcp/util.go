package mcp

import (
	"net/url"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
)

// This file ports the URL, share and breadcrumb helpers of
// server/mcp/util.ts.

// teamURL is team.url.
func (c *call) teamURL() string { return auth.TeamURL(c.deps.Auth, c.team) }

// absolute is new URL(path, team.url): a path resolved against the team's
// URL, and an absolute URL as it is.
func (c *call) absolute(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	base, err := url.Parse(c.teamURL())
	if err != nil {
		return path
	}
	ref, err := url.Parse(path)
	if err != nil {
		return path
	}
	return base.ResolveReference(ref).String()
}

// pathToURL is pathToUrl: the url and path fields of m made absolute.
func (c *call) pathToURL(m map[string]any) map[string]any {
	for _, key := range []string{"url", "path"} {
		if s, ok := m[key].(string); ok {
			m[key] = c.absolute(s)
		}
	}
	return m
}

// shareURLs are getPublicShareUrlsForDocuments and
// getPublicShareUrlsForCollections: the canonical URL of the published,
// unrevoked and unexpired share of each document or collection (column
// "documentId" or "outlineCollectionId"), the oldest when there are several.
func (c *call) shareURLs(column string, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	var shares []*core.Record
	err := c.E.App.RecordQuery("shares").
		AndWhere(dbx.HashExp{"teamId": c.team.Id, "published": true, "revokedAt": "", column: anySlice(ids)}).
		AndWhere(dbx.NewExp("([[expiresAt]] = '' OR [[expiresAt]] > {:now})", dbx.Params{"now": types.NowDateTime().String()})).
		OrderBy("createdAt ASC").All(&shares)
	if err != nil {
		return nil, err
	}
	for _, s := range shares {
		key := s.GetString(column)
		if _, ok := out[key]; ok {
			continue
		}
		out[key] = c.shareURL(s)
	}
	return out, nil
}

// shareURL is Share.canonicalUrl.
func (c *call) shareURL(s *core.Record) string {
	if domain := s.GetString("domain"); domain != "" {
		return auth.DomainURL(c.deps.Auth, domain)
	}
	id := s.GetString("urlId")
	if id == "" {
		id = s.Id
	}
	return c.teamURL() + "/s/" + id
}

func anySlice(ids []string) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// navigationNode is a node of a collection's documentStructure.
type navigationNode struct {
	ID       string           `json:"id"`
	Title    string           `json:"title"`
	URL      string           `json:"url"`
	Children []navigationNode `json:"children"`
}

// structure is Collection.structureFor: the collection's document tree.
func structure(collection *core.Record) []navigationNode {
	var nodes []navigationNode
	_ = collection.UnmarshalJSONField("documentStructure", &nodes)
	return nodes
}

// breadcrumb is buildBreadcrumb: the collection's name and the titles of
// the document's ancestors, joined with " › ". A document missing from the
// structure is at the collection's root.
func breadcrumb(documentID string, nodes []navigationNode, collectionName string) string {
	var find func(nodes []navigationNode, chain []string) []string
	find = func(nodes []navigationNode, chain []string) []string {
		for _, n := range nodes {
			if n.ID == documentID {
				return chain
			}
			if found := find(n.Children, append(chain[:len(chain):len(chain)], n.Title)); found != nil {
				return found
			}
		}
		return nil
	}
	return strings.Join(append([]string{collectionName}, find(nodes, []string{})...), " › ")
}

// presentNavigationNode is presentNavigationNode: a node with an absolute
// URL, and its children.
func (c *call) presentNavigationNode(n navigationNode) map[string]any {
	children := make([]any, len(n.Children))
	for i, child := range n.Children {
		children[i] = c.presentNavigationNode(child)
	}
	return map[string]any{"id": n.ID, "title": n.Title, "url": c.absolute(n.URL), "children": children}
}

// asString is v when it is a string, or "".
func asString(v any) string {
	s, _ := v.(string)
	return s
}
