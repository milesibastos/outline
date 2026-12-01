package present

import (
	"context"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Presenter renders collections and documents for one request.
type Presenter struct {
	App     core.App
	Content content.Converter
	// APIVersion is the request's x-api-version (see APIVersion).
	APIVersion int
	// ViewerID is the user the response is for, whose last view of each
	// document is presented.
	ViewerID string
}

// asData is whether responses carry ProseMirror data rather than markdown.
func (p *Presenter) asData() bool { return p.APIVersion >= 3 }

// CollectionOptions are presentCollection's options.
type CollectionOptions struct {
	// IncludeText always includes the markdown description.
	IncludeText bool
}

// Collection is presentCollection for a member of the workspace.
func (p *Presenter) Collection(ctx context.Context, c *core.Record, opts CollectionOptions) (map[string]any, error) {
	out, err := p.Collections(ctx, []*core.Record{c}, opts)
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// Collections presents several collections, loading the users who archived
// them in one query.
func (p *Presenter) Collections(ctx context.Context, cs []*core.Record, opts CollectionOptions) ([]map[string]any, error) {
	var archivers []string
	for _, c := range cs {
		archivers = append(archivers, c.GetString("archivedById"))
	}
	users, err := p.users(archivers)
	if err != nil {
		return nil, err
	}

	out := make([]map[string]any, len(cs))
	for i, c := range cs {
		res := map[string]any{
			"id":                 c.Id,
			"url":                collectionPath(c),
			"urlId":              c.GetString("urlId"),
			"name":               c.GetString("name"),
			"sort":               JSON(c, "sort"),
			"icon":               Nullable(c.GetString("icon")),
			"color":              Nullable(c.GetString("color")),
			"createdAt":          Time(c.GetDateTime("createdAt")),
			"updatedAt":          Time(c.GetDateTime("updatedAt")),
			"index":              Nullable(c.GetString("index")),
			"sharing":            c.GetBool("sharing"),
			"commenting":         JSON(c, "commenting"),
			"templateManagement": Nullable(c.GetString("templateManagement")),
			"permission":         Nullable(c.GetString("permission")),
			"ownerId":            Nullable(c.GetString("ownerId")),
			"ownerIds":           Strings(c, "ownerIds"),
			"deletedAt":          Time(c.GetDateTime("deletedAt")),
			"archivedAt":         Time(c.GetDateTime("archivedAt")),
			"deprecatedReason":   Nullable(c.GetString("deprecatedReason")),
		}
		if by := users[c.GetString("archivedById")]; by != nil {
			res["archivedBy"] = User(by)
		}
		if p.asData() {
			data, err := p.collectionData(ctx, c)
			if err != nil {
				return nil, err
			}
			res["data"] = data
		}
		if !p.asData() || opts.IncludeText {
			res["description"] = Nullable(c.GetString("description"))
		}
		if meta := JSON(c, "sourceMetadata"); meta != nil {
			var m map[string]any
			_ = c.UnmarshalJSONField("sourceMetadata", &m)
			res["sourceMetadata"] = map[string]any{
				"externalId":    m["externalId"],
				"externalName":  m["externalName"],
				"createdByName": m["createdByName"],
			}
		}
		out[i] = res
	}
	return out, nil
}

// collectionData is DocumentHelper.toJSON for a collection: its content, or
// its description parsed when it has no content yet.
func (p *Presenter) collectionData(ctx context.Context, c *core.Record) (any, error) {
	if data := JSON(c, "content"); data != nil {
		return data, nil
	}
	return p.Content.MarkdownToProsemirror(ctx, c.GetString("description"))
}

// DocumentOptions are presentDocument's options.
type DocumentOptions struct {
	// IncludeText always includes the markdown text.
	IncludeText bool
	// BacklinkIDs are included as backlinkIds when set.
	BacklinkIDs []string
}

// Document is presentDocument for a member of the workspace.
func (p *Presenter) Document(ctx context.Context, d *policy.Document, opts DocumentOptions) (map[string]any, error) {
	out, err := p.Documents(ctx, []*policy.Document{d}, opts)
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// Documents is presentDocuments: it loads the users, views, collections and
// imports the documents refer to in one query each.
func (p *Presenter) Documents(ctx context.Context, docs []*policy.Document, opts DocumentOptions) ([]map[string]any, error) {
	var userIDs, docIDs, collectionIDs, importIDs []string
	for _, d := range docs {
		userIDs = append(userIDs, d.GetString("createdById"), d.GetString("lastModifiedById"), d.GetString("deletedById"))
		docIDs = append(docIDs, d.Id)
		// Deleted collections are not loaded with the document, and
		// isCollectionDeleted needs them.
		if cid := d.GetString("outlineCollectionId"); cid != "" && d.Collection == nil {
			collectionIDs = append(collectionIDs, cid)
		}
		if d.GetString("importId") != "" && JSON(d.Record, "sourceMetadata") != nil {
			importIDs = append(importIDs, d.GetString("importId"))
		}
	}
	users, err := p.users(userIDs)
	if err != nil {
		return nil, err
	}
	views, err := p.lastViews(docIDs)
	if err != nil {
		return nil, err
	}
	collections, err := byID(p.App, "collections", collectionIDs)
	if err != nil {
		return nil, err
	}
	imports, err := byID(p.App, "file_operations", importIDs)
	if err != nil {
		return nil, err
	}

	out := make([]map[string]any, len(docs))
	for i, d := range docs {
		data, err := p.documentData(ctx, d.Record)
		if err != nil {
			return nil, err
		}
		res := map[string]any{
			"id":                  d.Id,
			"url":                 documentPath(d.Record),
			"path":                documentPath(d.Record),
			"urlId":               d.GetString("urlId"),
			"title":               d.GetString("title"),
			"icon":                Nullable(d.GetString("icon")),
			"color":               Nullable(d.GetString("color")),
			"tasks":               Tasks(data),
			"language":            Nullable(d.GetString("language")),
			"createdAt":           Time(d.GetDateTime("createdAt")),
			"createdBy":           User(users[d.GetString("createdById")]),
			"updatedAt":           Time(d.GetDateTime("updatedAt")),
			"updatedBy":           User(users[d.GetString("lastModifiedById")]),
			"publishedAt":         Time(d.GetDateTime("publishedAt")),
			"archivedAt":          Time(d.GetDateTime("archivedAt")),
			"deprecatedReason":    Nullable(d.GetString("deprecatedReason")),
			"deletedAt":           Time(d.GetDateTime("deletedAt")),
			"collaboratorIds":     Strings(d.Record, "collaboratorIds"),
			"ownerIds":            Strings(d.Record, "ownerIds"),
			"revision":            d.GetInt("revisionCount"),
			"stateGeneration":     d.GetInt("stateGeneration"),
			"fullWidth":           d.GetBool("fullWidth"),
			"preferences":         JSON(d.Record, "preferences"),
			"collectionId":        Nullable(d.GetString("outlineCollectionId")),
			"parentDocumentId":    Nullable(d.GetString("parentDocumentId")),
			"lastViewedAt":        views[d.Id],
			"isCollectionDeleted": isCollectionDeleted(d, collections),
			"templateId":          Nullable(d.GetString("templateId")),
			"insightsEnabled":     d.GetBool("insightsEnabled"),
			"popularityScore":     d.GetFloat("popularityScore"),
		}
		if p.asData() {
			res["data"] = data
		}
		if !p.asData() || opts.IncludeText {
			text, err := p.Content.ProsemirrorToMarkdown(ctx, data, "")
			if err != nil {
				return nil, err
			}
			res["text"] = text
		}
		if opts.BacklinkIDs != nil {
			res["backlinkIds"] = opts.BacklinkIDs
		}
		if s := d.GetString("summary"); s != "" {
			res["summary"] = s
		}
		// The owner of the personal collection the document is in.
		switch {
		case d.GetString("outlineCollectionId") == "":
			res["ownerId"] = nil
		case d.Collection != nil:
			res["ownerId"] = Nullable(d.Collection.GetString("ownerId"))
		}
		if by := users[d.GetString("deletedById")]; by != nil {
			res["deletedBy"] = User(by)
		}
		if JSON(d.Record, "sourceMetadata") != nil {
			var meta map[string]any
			_ = d.UnmarshalJSONField("sourceMetadata", &meta)
			importedAt, importType := Time(d.GetDateTime("createdAt")), any(nil)
			if src := imports[d.GetString("importId")]; src != nil {
				importedAt, importType = Time(src.GetDateTime("createdAt")), Nullable(src.GetString("format"))
			}
			res["sourceMetadata"] = map[string]any{
				"importedAt":         importedAt,
				"importType":         importType,
				"createdByName":      meta["createdByName"],
				"fileName":           meta["fileName"],
				"originalDocumentId": meta["originalDocumentId"],
			}
		}
		out[i] = res
	}
	return out, nil
}

// documentData is DocumentHelper.toJSON for a document: its content, else
// its Y.js state read by the sidecar, else its markdown text parsed.
func (p *Presenter) documentData(ctx context.Context, d *core.Record) (content.Data, error) {
	if data := JSON(d, "content"); data != nil {
		return content.Data(d.GetString("content")), nil
	}
	if state := d.GetString("state"); state != "" {
		return p.Content.StateToProsemirror(ctx, state)
	}
	return p.Content.MarkdownToProsemirror(ctx, d.GetString("text"))
}

func isCollectionDeleted(d *policy.Document, loaded map[string]*core.Record) bool {
	if d.GetDateTime("deletedAt").IsZero() && d.GetDateTime("archivedAt").IsZero() {
		return false
	}
	c := loaded[d.GetString("outlineCollectionId")]
	if d.Collection != nil {
		c = d.Collection.Record
	}
	return c != nil && !c.GetDateTime("deletedAt").IsZero()
}

// users loads users by id, deleted ones included.
func (p *Presenter) users(ids []string) (map[string]*core.Record, error) {
	return byID(p.App, "users", ids)
}

// lastViews returns when the viewer last viewed each document.
func (p *Presenter) lastViews(docIDs []string) (map[string]any, error) {
	out := map[string]any{}
	if p.ViewerID == "" || len(docIDs) == 0 {
		return out, nil
	}
	var views []*core.Record
	err := p.App.RecordQuery("views").
		AndWhere(dbx.HashExp{"userId": p.ViewerID}).
		AndWhere(dbx.In("documentId", anys(docIDs)...)).
		All(&views)
	if err != nil {
		return nil, err
	}
	for _, v := range views {
		out[v.GetString("documentId")] = Time(v.GetDateTime("updatedAt"))
	}
	return out, nil
}

// byID loads the records of a collection with the given ids, skipping
// empty and repeated ids.
func byID(app core.App, collection string, ids []string) (map[string]*core.Record, error) {
	out := map[string]*core.Record{}
	var unique []any
	for _, id := range ids {
		if id != "" && out[id] == nil {
			out[id] = nil
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return out, nil
	}
	var recs []*core.Record
	if err := app.RecordQuery(collection).AndWhere(dbx.In("id", unique...)).All(&recs); err != nil {
		return nil, err
	}
	for _, r := range recs {
		out[r.Id] = r
	}
	return out, nil
}

func anys(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
