package documents

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file is the templates.* endpoints and documents.templatize.
// Templates are Outline's Template model, which shares the documents table
// (template = true): the Document hooks leave them alone, and their events
// are named templates.* (see events.Record).

// maxTemplateRequestTitle is the request schemas' limit on a title; the
// model's own limit is maxTitleLength.
const maxTemplateRequestTitle = 255

// templateSortColumns are the columns templates.list sorts by.
var templateSortColumns = map[string]bool{"createdAt": true, "updatedAt": true, "publishedAt": true, "title": true, "collectionId": true}

// findTemplate is Template.findByPk: a template by id or slug, nil when
// there is none.
func findTemplate(app core.App, id string, withDeleted bool) (*core.Record, error) {
	rec, err := records.FindByPk(app, documentsName, id, withDeleted)
	if err != nil || rec == nil || !rec.GetBool("template") {
		return nil, err
	}
	return rec, nil
}

// loadTemplate finds a template, 404 when there is none, and authorizes
// the action on it. withDeleted also finds deleted templates and keeps
// their deleted collection (paranoid: false).
func loadTemplate(r *service.Request, app core.App, id, action string, withDeleted bool) (*policy.Document, error) {
	rec, err := findTemplate(app, id, withDeleted)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, api.NotFoundError()
	}
	ts, err := policy.LoadDocuments(app, r.Actor, []*core.Record{rec}, withDeleted)
	if err != nil {
		return nil, err
	}
	if !policy.CanTemplate(r.Actor, action, ts[0]) {
		return nil, api.AuthorizationError()
	}
	return ts[0], nil
}

// authorizeTemplateCollection authorizes createTemplate on the collection,
// or on the workspace for a workspace template ("").
func authorizeTemplateCollection(r *service.Request, app core.App, collectionID string) error {
	if collectionID == "" {
		if !policy.CanCreateTemplate(r.Actor) {
			return api.AuthorizationError()
		}
		return nil
	}
	_, err := collections.Load(r, app, collectionID, "createTemplate", false)
	return err
}

// respondTemplates responds with the templates and their policies.
func respondTemplates(r *service.Request, ts []*policy.Document, pagination map[string]any) error {
	recs := make([]*core.Record, len(ts))
	for i, t := range ts {
		recs[i] = t.Record
	}
	data, err := r.Present.Templates(recs)
	if err != nil {
		return err
	}
	body := map[string]any{"data": data, "policies": policy.TemplatePolicies(r.Actor, ts)}
	if pagination != nil {
		body["pagination"] = pagination
	} else {
		body["data"] = data[0]
	}
	return api.OK(r.E, body)
}

// respondTemplate responds with the template as committed.
func respondTemplate(r *service.Request, id string, withDeleted bool) error {
	rec, err := findTemplate(r.E.App, id, withDeleted)
	if err != nil {
		return err
	}
	if rec == nil {
		return api.NotFoundError()
	}
	ts, err := policy.LoadDocuments(r.E.App, r.Actor, []*core.Record{rec}, withDeleted)
	if err != nil {
		return err
	}
	return respondTemplates(r, ts, nil)
}

// createTemplate saves a new template of the actor's with the attributes
// (Template.createWithCtx), with a templates.create event.
func createTemplate(r *service.Request, tx core.App, attrs map[string]any) (*core.Record, error) {
	t, err := records.NewIn(tx, documentsName)
	if err != nil {
		return nil, err
	}
	t.Load(map[string]any{
		"template":         true,
		"teamId":           r.Actor.TeamID(),
		"createdById":      r.Actor.ID(),
		"lastModifiedById": r.Actor.ID(),
	})
	t.Load(attrs)
	if err := validateTemplate(t); err != nil {
		return nil, err
	}
	return t, tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "create"}), t)
}

// validateTemplate is the Template model's validation of the title.
func validateTemplate(t *core.Record) error {
	if utf8.RuneCountInString(t.GetString("title")) > maxTitleLength {
		return api.ValidationError("Template title must be %d characters or less", maxTitleLength)
	}
	return nil
}

// readTemplateData reads data, ProseMirror JSON, when it is set.
func readTemplateData(b api.Body) (content.Data, error) {
	if !b.Set("data") {
		return nil, nil
	}
	var doc struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(b["data"], &doc) != nil || doc.Type != "doc" {
		return nil, api.ValidationError("data: Invalid data")
	}
	return content.Data(b["data"]), nil
}

// readTemplateTitle reads an optional title of at most 255 characters.
func readTemplateTitle(b api.Body) (string, bool, error) {
	title, ok, err := api.Get[string](b, "title")
	if err == nil && utf8.RuneCountInString(title) > maxTemplateRequestTitle {
		err = api.ValidationError("title: Too big: expected string to have <=%d characters", maxTemplateRequestTitle)
	}
	return title, ok, err
}

// publishedAt is a template's publishedAt when it is published now.
func publishedAt(publish bool) any {
	if publish {
		return types.NowDateTime()
	}
	return ""
}

// --- templates.create ------------------------------------------------------

func (h *handlers) createTemplateHandler(r *service.Request, b api.Body) error {
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}
	title, _, err := readTemplateTitle(b)
	if err != nil {
		return err
	}
	data, err := readTemplateData(b)
	if err != nil {
		return err
	}
	icon, err := b.String("icon")
	if err != nil {
		return err
	}
	color, err := collections.ReadColor(b)
	if err != nil {
		return err
	}
	publish, err := b.Bool("publish", true)
	if err != nil {
		return err
	}
	if publish && (data == nil || content.IsEmpty(data)) {
		return api.ValidationError("A published template must have content")
	}
	if err := authorizeTemplateCollection(r, r.E.App, collectionID); err != nil {
		return err
	}

	var t *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		attrs := map[string]any{
			"title":               title,
			"icon":                icon,
			"color":               color,
			"content":             data,
			"outlineCollectionId": collectionID,
			"publishedAt":         publishedAt(publish),
			"editorVersion":       r.E.Request.Header.Get("x-editor-version"),
		}
		if id != "" {
			attrs["id"] = id
		}
		t, err = createTemplate(r, tx, attrs)
		return err
	})
	if err != nil {
		return err
	}
	return respondTemplate(r, t.Id, false)
}

// --- templates.list --------------------------------------------------------

func (h *handlers) listTemplates(r *service.Request, b api.Body) error {
	sort, direction, err := readSort(b, templateSortColumns)
	if err != nil {
		return err
	}
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}
	text, err := b.String("query")
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	app := r.E.App

	// Template.accessibleWhere: workspace templates, and templates where
	// the actor could read a document. Drafts are their creator's.
	where := []dbx.Expression{
		dbx.HashExp{"documents.template": true, "documents.deletedAt": ""},
		dbx.HashExp{"documents.teamId": r.Actor.TeamID()},
		dbx.Or(dbx.HashExp{"documents.outlineCollectionId": ""}, policy.AccessibleDocuments(r.Actor, false)),
		dbx.Or(isPublished, dbx.HashExp{"documents.createdById": r.Actor.ID()}),
	}
	if collectionID != "" {
		if _, err := collections.Load(r, app, collectionID, "readDocument", false); err != nil {
			return err
		}
		where = append(where, dbx.HashExp{"documents.outlineCollectionId": collectionID})
	}
	if text != "" {
		where = append(where, titleContains(text))
	}
	if sort == "collectionId" {
		sort = "outlineCollectionId"
	}
	var recs []*core.Record
	err = app.RecordQuery(documentsName).AndWhere(dbx.And(where...)).
		OrderBy(orderBy(documentsName, sort, direction)...).
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).All(&recs)
	if err != nil {
		return err
	}
	var total int
	if err := app.DB().Select("count(*)").From(documentsName).Where(dbx.And(where...)).Row(&total); err != nil {
		return err
	}
	ts, err := policy.LoadDocuments(app, r.Actor, recs, false)
	if err != nil {
		return err
	}
	info := page.Info()
	info["total"] = total
	return respondTemplates(r, ts, info)
}

// --- templates.info, delete and restore -------------------------------------

func (h *handlers) templateInfo(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	t, err := loadTemplate(r, r.E.App, id, "read", false)
	if err != nil {
		return err
	}
	return respondTemplates(r, []*policy.Document{t}, nil)
}

func (h *handlers) deleteTemplate(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		t, err := loadTemplate(r, tx, id, "delete", false)
		if err != nil {
			return err
		}
		t.Set("deletedAt", types.NowDateTime())
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "delete"}), t.Record)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

func (h *handlers) restoreTemplate(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	var t *policy.Document
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if t, err = loadTemplate(r, tx, id, "restore", true); err != nil {
			return err
		}
		t.Set("deletedAt", "")
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "restore"}), t.Record)
	})
	if err != nil {
		return err
	}
	return respondTemplates(r, []*policy.Document{t}, nil)
}

// --- templates.duplicate ---------------------------------------------------

func (h *handlers) duplicateTemplate(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	title, titleSet, err := api.Get[string](b, "title")
	if err != nil {
		return err
	}
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}
	app := r.E.App
	original, err := loadTemplate(r, app, id, "duplicate", false)
	if err != nil {
		return err
	}
	if !b.Has("collectionId") {
		collectionID = original.GetString("outlineCollectionId")
	}
	if !titleSet {
		title = original.GetString("title")
	}
	if err := authorizeTemplateCollection(r, app, collectionID); err != nil {
		return err
	}
	var t *core.Record
	err = app.RunInTransaction(func(tx core.App) error {
		t, err = createTemplate(r, tx, map[string]any{
			"title":               title,
			"outlineCollectionId": collectionID,
			"publishedAt":         publishedAt(!original.IsDraft()),
			"content":             original.Get("content"),
			"icon":                original.GetString("icon"),
			"color":               original.GetString("color"),
			"fullWidth":           original.GetBool("fullWidth"),
		})
		return err
	})
	if err != nil {
		return err
	}
	return respondTemplate(r, t.Id, false)
}

// --- templates.update ------------------------------------------------------

func (h *handlers) updateTemplate(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	title, titleSet, err := api.Get[string](b, "title")
	if err != nil {
		return err
	}
	data, err := readTemplateData(b)
	if err != nil {
		return err
	}
	icon, err := b.String("icon")
	if err != nil {
		return err
	}
	color, err := collections.ReadColor(b)
	if err != nil {
		return err
	}
	fullWidth, fullWidthSet, err := api.Get[bool](b, "fullWidth")
	if err != nil {
		return err
	}
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}
	publish, err := b.Bool("publish", false)
	if err != nil {
		return err
	}
	app := r.E.App
	var t *policy.Document
	err = app.RunInTransaction(func(tx core.App) error {
		if t, err = loadTemplate(r, tx, id, "update", false); err != nil {
			return err
		}
		if b.Has("collectionId") {
			if err := authorizeTemplateCollection(r, tx, collectionID); err != nil {
				return err
			}
			t.Set("outlineCollectionId", collectionID)
		}
		if data != nil {
			t.Set("content", data)
		}
		if publish && t.IsDraft() {
			if records.IsNull(t.Record, "content") || content.IsEmpty(content.Data(t.GetString("content"))) {
				return api.ValidationError("A published template must have content")
			}
			t.Set("publishedAt", types.NowDateTime())
		}
		if titleSet {
			t.Set("title", title)
		}
		if b.Has("icon") {
			t.Set("icon", icon)
		}
		if b.Has("color") {
			t.Set("color", color)
		}
		if fullWidthSet {
			t.Set("fullWidth", fullWidth)
		}
		if err := validateTemplate(t.Record); err != nil {
			return err
		}
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "update"}), t.Record)
	})
	if err != nil {
		return err
	}
	return respondTemplate(r, t.Id, false)
}

// --- documents.templatize --------------------------------------------------

func (h *handlers) templatize(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	collectionID, err := b.String("collectionId")
	if err != nil {
		return err
	}
	if !b.Has("publish") {
		return api.ValidationError("publish: Invalid input: expected boolean, received undefined")
	}
	publish, err := b.Bool("publish", false)
	if err != nil {
		return err
	}
	app := r.E.App
	original, err := load(r, app, id, "update", false)
	if err != nil {
		return err
	}
	if err := authorizeTemplateCollection(r, app, collectionID); err != nil {
		return err
	}
	var t *core.Record
	err = app.RunInTransaction(func(tx core.App) error {
		c, err := collections.Find(tx, collectionID, false)
		if err != nil {
			return err
		}
		collectionID = ""
		if c != nil {
			collectionID = c.Id
		}
		t, err = createTemplate(r, tx, map[string]any{
			"editorVersion":       original.GetString("editorVersion"),
			"outlineCollectionId": collectionID,
			"publishedAt":         publishedAt(publish),
			"icon":                original.GetString("icon"),
			"color":               original.GetString("color"),
			"title":               original.GetString("title"),
			"content":             original.Get("content"),
		})
		return err
	})
	if err != nil {
		return err
	}
	return respondTemplate(r, t.Id, false)
}
