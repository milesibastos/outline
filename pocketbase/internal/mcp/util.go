package mcp

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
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
		AndWhere(dbx.HashExp{"teamId": c.team.Id, "published": true, "revokedAt": "", column: list.ToInterfaceSlice(ids)}).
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
		out[key] = auth.ShareURL(c.deps.Auth, c.team, s)
	}
	return out, nil
}

// breadcrumbMap is buildBreadcrumbMap: the breadcrumb of every document in
// the structure, in one walk. A breadcrumb is the collection's name and the
// titles of the document's ancestors, joined with " › ".
func breadcrumbMap(nodes []documents.Node, collectionName string) map[string]string {
	out := map[string]string{}
	var walk func(nodes []documents.Node, chain []string)
	walk = func(nodes []documents.Node, chain []string) {
		b := strings.Join(append([]string{collectionName}, chain...), " › ")
		for _, n := range nodes {
			out[n.ID] = b
			walk(n.Children, append(chain[:len(chain):len(chain)], n.Title))
		}
	}
	walk(nodes, nil)
	return out
}

// crumbs are the breadcrumbs of a collection's documents.
type crumbs struct {
	name string
	byID map[string]string
}

func newCrumbs(col *policy.Collection) *crumbs {
	name := col.GetString("name")
	return &crumbs{name, breadcrumbMap(documents.Structure(col.Record), name)}
}

// of is buildBreadcrumb: a document missing from the structure is at the
// collection's root.
func (cr *crumbs) of(documentID string) string {
	if b, ok := cr.byID[documentID]; ok {
		return b
	}
	return cr.name
}

// docRef names a document and its collection.
type docRef struct{ id, collectionID string }

// breadcrumbs is getBreadcrumbsForDocuments: the breadcrumb of each
// document in a collection the actor can read, so names they may not see
// are not leaked. Each collection's structure is walked once; known are
// collections already loaded with at least read access.
func (c *call) breadcrumbs(docs []docRef, known ...*policy.Collection) (map[string]string, error) {
	byCollection := map[string]*crumbs{}
	for _, col := range known {
		byCollection[col.Id] = newCrumbs(col)
	}
	out := map[string]string{}
	for _, d := range docs {
		if d.collectionID == "" {
			continue
		}
		cr, seen := byCollection[d.collectionID]
		if !seen {
			col, err := c.collection(d.collectionID, "read")
			if err != nil {
				return nil, err
			}
			if col != nil {
				cr = newCrumbs(col)
			}
			byCollection[d.collectionID] = cr
		}
		if cr != nil {
			out[d.id] = cr.of(d.id)
		}
	}
	return out, nil
}

// breadcrumb is getDocumentBreadcrumb: the document's location, or "" when
// it has no collection or the actor cannot read it.
func (c *call) breadcrumb(documentID, collectionID string) (string, error) {
	b, err := c.breadcrumbs([]docRef{{documentID, collectionID}})
	return b[documentID], err
}

// siblingIndexes is buildSiblingIndexMap: each document's position among
// its siblings in the structure.
func siblingIndexes(nodes []documents.Node) map[string]int {
	out := map[string]int{}
	var walk func(nodes []documents.Node)
	walk = func(nodes []documents.Node) {
		for i, n := range nodes {
			out[n.ID] = i
			walk(n.Children)
		}
	}
	walk(nodes)
	return out
}

// presentNavigationNodes is presentNavigationNode for each node: its id,
// title, absolute URL and children.
func (c *call) presentNavigationNodes(nodes []documents.Node) []any {
	out := make([]any, len(nodes))
	for i, n := range nodes {
		out[i] = map[string]any{"id": n.ID, "title": n.Title, "url": c.absolute(n.URL), "children": c.presentNavigationNodes(n.Children)}
	}
	return out
}

// asString is v when it is a string, or "".
func asString(v any) string {
	s, _ := v.(string)
	return s
}

// addShareURL sets m's shareUrl to the public share of the document or
// collection id, when it has one (see shareURLs).
func (c *call) addShareURL(m map[string]any, column, id string) error {
	shares, err := c.shareURLs(column, []string{id})
	if u, ok := shares[id]; ok {
		m["shareUrl"] = u
	}
	return err
}

// collection is the collection when the actor may perform action on it, or
// nil when it is missing or they may not.
func (c *call) collection(id, action string) (*policy.Collection, error) {
	col, err := collections.Load(c.Request, c.E.App, id, action, false)
	if forbidden(err) {
		return nil, nil
	}
	return col, err
}

// uuidOf is the uuid of the record that id names, an API method taking the
// uuid where a tool also takes a urlId. find is the model's lookup, and a
// missing record is the authorization error Outline gives it.
func (c *call) uuidOf(id string, find func(core.App, string, bool) (*core.Record, error)) (string, error) {
	if u, ok := urls.CanonicalUUID(id); ok {
		return u, nil
	}
	rec, err := find(c.E.App, id, false)
	if err != nil {
		return "", err
	}
	if rec == nil {
		return "", api.AuthorizationError()
	}
	return rec.Id, nil
}

// forbidden tells whether err is an authorization error.
func forbidden(err error) bool {
	var apiErr *api.Error
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden
}

// markdown is ProseMirror data as markdown, through the sidecar, or "" for
// no data.
func (c *call) markdown(data any) (string, error) {
	if data == nil {
		return "", nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	return c.deps.Content.ProsemirrorToMarkdown(c.Ctx, content.Data(raw), content.MarkdownOptions{})
}
