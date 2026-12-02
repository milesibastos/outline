package mcp

import (
	"encoding/json"
	"net/url"
	"path"
	"strings"
	"unicode/utf16"

	"github.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// This file ports server/mcp/tools/fetch.ts.

// selfTokens are the user ids that name the actor.
var selfTokens = []string{"self", "me", "current_user"}

// defaultTextLimit is how many characters of text a fetch returns by
// default.
const defaultTextLimit = 16_000

func fetchTools(c *call) []*Tool {
	var types []string
	for _, r := range []struct{ resource, method string }{
		{"document", "documents.info"},
		{"collection", "collections.info"},
		{"user", "users.info"},
		{"attachment", "attachments.info"},
		{"template", "templates.info"},
	} {
		if c.can(r.method) {
			types = append(types, r.resource)
		}
	}
	if len(types) == 0 {
		return nil
	}
	return []*Tool{{
		Name:        "fetch",
		Title:       "Fetch",
		Description: `Fetches a document, collection, user, attachment, or template by type and ID. When fetching a collection the response includes the full hierarchical document tree. For users, "current_user" can be used as the ID to get the authenticated user. For attachments, the response includes a short-lived signed URL that can be used to download the file contents directly. For templates, the response includes the template body as markdown. Document and template text is returned in pages: when the response includes nextOffset, call fetch again with offset set to that value to read the next page.`,
		Annotations: ReadOnly,
		Input: Schema{
			{Name: "resource", Kind: String, Enum: types, Description: "The resource to fetch."},
			{Name: "id", Kind: String, Description: `The unique identifier or URL. For users, "current_user" returns the authenticated user.`},
			{Name: "offset", Kind: Integer, Coerce: true, Default: 0, Min: Int(0), Description: "For documents and templates, the character offset to start reading text from. Use nextOffset from the previous response. Defaults to 0."},
			{Name: "limit", Kind: Integer, Coerce: true, Default: defaultTextLimit, Min: Int(1), Max: Int(100_000), Description: "For documents and templates, the maximum number of text characters to return. Defaults to 16000, max 100000."},
		},
		Run: c.fetch,
	}}
}

// textPage is a page of a document's or template's text.
type textPage struct {
	text       string
	nextOffset int
	textLength int
}

// paginateText is paginateText: limit characters of text from offset, cut
// at the last line break when more follows. Offsets count UTF-16 code
// units, as JavaScript strings do, so they match the Node server's.
func paginateText(text string, offset, limit int) textPage {
	units := utf16.Encode([]rune(text))
	start := min(offset, len(units))
	end := min(start+limit*2, len(units))
	page := []rune(string(utf16.Decode(units[start:end])))
	if len(page) > limit {
		page = page[:limit]
	}
	pageUnits := utf16.Encode(page)
	if start+len(pageUnits) < len(units) {
		if i := lastIndex(pageUnits, '\n'); i > 0 {
			pageUnits = pageUnits[:i+1]
		}
	}
	out := textPage{text: string(utf16.Decode(pageUnits))}
	if next := start + len(pageUnits); next < len(units) {
		out.nextOffset, out.textLength = next, len(units)
	}
	return out
}

func lastIndex(units []uint16, u uint16) int {
	for i := len(units) - 1; i >= 0; i-- {
		if units[i] == u {
			return i
		}
	}
	return -1
}

// paged is a fetch result with text: the metadata, with the page's
// position when more text follows, then the text.
func paged(metadata map[string]any, page textPage) *Result {
	if page.textLength > 0 {
		metadata["textLength"] = page.textLength
		metadata["nextOffset"] = page.nextOffset
	}
	return &Result{Content: []Content{JSONText(metadata), Text(page.text)}}
}

// extractID is extractId: the id query parameter or last path segment of a
// URL, or the value as it is.
func extractID(v string) string {
	if !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
		return v
	}
	u, err := url.Parse(v)
	if err != nil {
		return v
	}
	if id := u.Query().Get("id"); id != "" {
		return id
	}
	segments := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	if len(segments) == 0 {
		return v
	}
	return segments[len(segments)-1]
}

func (c *call) fetch(args Args) (*Result, error) {
	id := extractID(args.String("id"))
	offset, limit := args.Int("offset", 0), args.Int("limit", defaultTextLimit)
	switch args.String("resource") {
	case "document":
		return c.fetchDocument(id, offset, limit)
	case "collection":
		return c.fetchCollection(id)
	case "user":
		return c.fetchUser(id)
	case "attachment":
		return c.fetchAttachment(id)
	case "template":
		return c.fetchTemplate(id, offset, limit)
	}
	return ErrorResult("Unknown resource: " + args.String("resource")), nil
}

func (c *call) fetchDocument(id string, offset, limit int) (*Result, error) {
	var doc map[string]any
	if err := c.api("documents.info", map[string]any{"id": id}, &doc); err != nil {
		return nil, err
	}
	docID := asString(doc["id"])
	text := asString(doc["text"])
	delete(doc, "text")
	delete(doc, "data")

	count, err := c.commentCount(docID)
	if err != nil {
		return nil, err
	}
	doc["commentCount"] = count
	metadata := map[string]any{"document": c.pathToURL(doc)}
	if b, err := c.breadcrumb(docID, asString(doc["collectionId"])); err != nil {
		return nil, err
	} else if b != "" {
		metadata["breadcrumb"] = b
	}
	shares, err := c.shareURLs("documentId", []string{docID})
	if err != nil {
		return nil, err
	}
	if u, ok := shares[docID]; ok {
		metadata["shareUrl"] = u
	}
	return paged(metadata, paginateText(text, offset, limit)), nil
}

// commentCount is Document.commentCount: the comments of unresolved
// threads. Resolving a thread resolves its replies too.
func (c *call) commentCount(documentID string) (int64, error) {
	return c.E.App.CountRecords("comments", dbx.HashExp{"documentId": documentID, "deletedAt": "", "resolvedAt": ""})
}

// breadcrumb is getDocumentBreadcrumb: the document's location in its
// collection, or "" when it has none or the actor cannot read the
// collection, so names the actor may not see are not leaked.
func (c *call) breadcrumb(documentID, collectionID string) (string, error) {
	if collectionID == "" {
		return "", nil
	}
	app := c.E.App
	rec, err := collections.Find(app, collectionID, false)
	if err != nil || rec == nil {
		return "", err
	}
	col, err := policy.LoadCollection(app, c.Actor, rec)
	if err != nil {
		return "", err
	}
	if !policy.CanCollection(c.Actor, "read", col) {
		return "", nil
	}
	return breadcrumb(documentID, structure(rec), rec.GetString("name")), nil
}

func (c *call) fetchCollection(id string) (*Result, error) {
	var col map[string]any
	if err := c.api("collections.info", map[string]any{"id": id}, &col); err != nil {
		return nil, err
	}
	colID := asString(col["id"])
	metadata := c.pathToURL(presentCollection(col))
	shares, err := c.shareURLs("outlineCollectionId", []string{colID})
	if err != nil {
		return nil, err
	}
	if u, ok := shares[colID]; ok {
		metadata["shareUrl"] = u
	}

	// Admins can read a private collection's metadata without access to
	// its documents.
	app := c.E.App
	rec, err := collections.Find(app, colID, false)
	if err != nil || rec == nil {
		return nil, err
	}
	loaded, err := policy.LoadCollection(app, c.Actor, rec)
	if err != nil {
		return nil, err
	}
	if !policy.CanCollection(c.Actor, "readDocument", loaded) {
		return Success(metadata), nil
	}
	nodes := structure(rec)
	tree := make([]any, len(nodes))
	for i, n := range nodes {
		tree[i] = c.presentNavigationNode(n)
	}
	return SuccessList([]any{metadata, tree}), nil
}

func (c *call) fetchUser(id string) (*Result, error) {
	body := map[string]any{"id": id}
	if containsFold(selfTokens, id) {
		body = map[string]any{}
	}
	var user map[string]any
	if err := c.api("users.info", body, &user); err != nil {
		return nil, err
	}
	return Success(user), nil
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

func (c *call) fetchAttachment(id string) (*Result, error) {
	rec, err := c.E.App.FindRecordById("attachments", id)
	if err != nil {
		return nil, api.NotFoundError()
	}

	// Private attachments are readable by any member of their workspace:
	// attachments belong to the workspace, not to a document or user.
	if rec.GetString("teamId") != c.Actor.TeamID() {
		return nil, api.AuthorizationError()
	}
	signed, err := files.Config{SecretKey: c.deps.SecretKey, URL: strings.TrimRight(c.deps.Auth.URL, "/")}.
		SignedURL(rec.GetString("key"), files.DefaultSignedURLExpires)
	if err != nil {
		return nil, err
	}
	return Success(map[string]any{
		"id":          rec.Id,
		"name":        path.Base(rec.GetString("key")),
		"contentType": rec.GetString("contentType"),
		"size":        rec.GetInt("size"),
		"signedUrl":   signed,
	}), nil
}

func (c *call) fetchTemplate(id string, offset, limit int) (*Result, error) {
	var t map[string]any
	if err := c.api("templates.info", map[string]any{"id": id}, &t); err != nil {
		return nil, err
	}
	var text string
	if data, ok := t["data"]; ok && data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		if text, err = c.deps.Content.ProsemirrorToMarkdown(c.Ctx, content.Data(raw), ""); err != nil {
			return nil, err
		}
	}
	return paged(c.presentTemplate(t), paginateText(text, offset, limit)), nil
}
