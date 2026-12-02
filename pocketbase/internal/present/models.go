package present

import (
	"context"
	"errors"
	"sync"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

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
	users, err := byID(p.App, "users", archivers)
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
			"ownerIds":           c.GetStringSlice("ownerIds"),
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
		var m map[string]any
		if _ = c.UnmarshalJSONField("sourceMetadata", &m); m != nil {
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
	if data := rawJSON(c, "content"); data != nil {
		return data, nil
	}
	description := c.GetString("description")
	if description == "" {
		return emptyDoc, nil
	}
	return p.Content.MarkdownToProsemirror(ctx, description)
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
// imports the documents refer to in one query each, and converts content
// in the sidecar a few documents at a time.
func (p *Presenter) Documents(ctx context.Context, docs []*policy.Document, opts DocumentOptions) ([]map[string]any, error) {
	var userIDs, docIDs, collectionIDs, importIDs []string
	metas := make([]map[string]any, len(docs))
	for i, d := range docs {
		userIDs = append(userIDs, d.GetString("createdById"), d.GetString("lastModifiedById"), d.GetString("deletedById"))
		docIDs = append(docIDs, d.Id)
		// Deleted collections are not loaded with the document, and
		// isCollectionDeleted needs them.
		if d.Collection == nil {
			collectionIDs = append(collectionIDs, d.GetString("outlineCollectionId"))
		}
		_ = d.UnmarshalJSONField("sourceMetadata", &metas[i])
		if metas[i] != nil {
			importIDs = append(importIDs, d.GetString("importId"))
		}
	}
	userRecs, err := byID(p.App, "users", userIDs)
	if err != nil {
		return nil, err
	}
	users := make(map[string]map[string]any, len(userRecs))
	for id, u := range userRecs {
		users[id] = User(u)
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
	data, texts, err := p.convert(ctx, docs, !p.asData() || opts.IncludeText)
	if err != nil {
		return nil, err
	}

	out := make([]map[string]any, len(docs))
	for i, d := range docs {
		path := documentPath(d.Record)
		res := map[string]any{
			"id":                  d.Id,
			"url":                 path,
			"path":                path,
			"urlId":               d.GetString("urlId"),
			"title":               d.GetString("title"),
			"icon":                Nullable(d.GetString("icon")),
			"color":               Nullable(d.GetString("color")),
			"tasks":               Tasks(data[i]),
			"language":            Nullable(d.GetString("language")),
			"createdAt":           Time(d.GetDateTime("createdAt")),
			"createdBy":           users[d.GetString("createdById")],
			"updatedAt":           Time(d.GetDateTime("updatedAt")),
			"updatedBy":           users[d.GetString("lastModifiedById")],
			"publishedAt":         Time(d.GetDateTime("publishedAt")),
			"archivedAt":          Time(d.GetDateTime("archivedAt")),
			"deprecatedReason":    Nullable(d.GetString("deprecatedReason")),
			"deletedAt":           Time(d.GetDateTime("deletedAt")),
			"collaboratorIds":     d.GetStringSlice("collaboratorIds"),
			"ownerIds":            d.GetStringSlice("ownerIds"),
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
			res["data"] = data[i]
		}
		if texts != nil {
			res["text"] = texts[i]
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
			res["deletedBy"] = by
		}
		if meta := metas[i]; meta != nil {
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

// sidecarConcurrency bounds the sidecar calls one response makes at once.
const sidecarConcurrency = 8

// convert returns each document's data and, when withText is set, its
// markdown. Documents whose content is stored need no sidecar call for
// their data; the others and every markdown conversion run in parallel.
func (p *Presenter) convert(ctx context.Context, docs []*policy.Document, withText bool) ([]content.Data, []string, error) {
	data := make([]content.Data, len(docs))
	var texts []string
	if withText {
		texts = make([]string, len(docs))
	}
	errs := make([]error, len(docs))
	sem := make(chan struct{}, sidecarConcurrency)
	var wg sync.WaitGroup
	for i, d := range docs {
		if data[i] = rawJSON(d.Record, "content"); data[i] != nil && !withText {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			if data[i] == nil {
				if data[i], errs[i] = p.documentData(ctx, d.Record); errs[i] != nil {
					return
				}
			}
			if withText {
				texts[i], errs[i] = p.Content.ProsemirrorToMarkdown(ctx, data[i], "")
			}
		}()
	}
	wg.Wait()
	return data, texts, errors.Join(errs...)
}

// documentData is DocumentHelper.toJSON for a document without stored
// content: its Y.js state read by the sidecar, else its markdown text parsed.
func (p *Presenter) documentData(ctx context.Context, d *core.Record) (content.Data, error) {
	if state := d.GetString("state"); state != "" {
		return p.Content.StateToProsemirror(ctx, state)
	}
	return p.Content.MarkdownToProsemirror(ctx, d.GetString("text"))
}

// emptyDoc is the ProseMirror data of an empty description.
var emptyDoc = content.Data(`{"type":"doc","content":[{"type":"paragraph"}]}`)

// rawJSON returns a JSON field's stored bytes, or nil when it is empty.
func rawJSON(rec *core.Record, field string) content.Data {
	raw, _ := rec.GetRaw(field).(types.JSONRaw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return content.Data(raw)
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

// lastViews returns when the viewer last viewed each document.
func (p *Presenter) lastViews(docIDs []string) (map[string]any, error) {
	out := map[string]any{}
	if p.ViewerID == "" || len(docIDs) == 0 {
		return out, nil
	}
	var views []*core.Record
	err := p.App.RecordQuery("views").
		AndWhere(dbx.HashExp{"userId": p.ViewerID}).
		AndWhere(dbx.In("documentId", list.ToInterfaceSlice(docIDs)...)).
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
	ids = list.NonzeroUniques(ids)
	if len(ids) == 0 {
		return out, nil
	}
	recs, err := app.FindRecordsByIds(collection, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		out[r.Id] = r
	}
	return out, nil
}
