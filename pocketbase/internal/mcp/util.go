package mcp

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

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

// breadcrumb is buildBreadcrumb: the collection's name and the titles of
// the document's ancestors, joined with " › ". A document missing from the
// structure is at the collection's root.
func breadcrumb(documentID string, nodes []documents.Node, collectionName string) string {
	var find func(nodes []documents.Node, chain []string) []string
	find = func(nodes []documents.Node, chain []string) []string {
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
