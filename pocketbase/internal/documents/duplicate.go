package documents

import (
	"slices"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// This file is documents.duplicate and documentDuplicator.

// duplicateItem is a document to duplicate, with what its duplicate gets.
type duplicateItem struct {
	original  *core.Record
	id, urlID string
	title     string
	content   content.Data
	text      string
	children  []*duplicateItem
}

func (h *handlers) duplicate(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	title, titleSet, err := api.Get[string](b, "title")
	if err != nil {
		return err
	}
	recursive, err := b.Bool("recursive", false)
	if err != nil {
		return err
	}
	publishNow, publishSet, err := api.Get[bool](b, "publish")
	if err != nil {
		return err
	}
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}
	parentID, err := b.OptionalUUID("parentDocumentId")
	if err != nil {
		return err
	}

	app := r.E.App
	d, err := load(r, app, id, "duplicate", false)
	if err != nil {
		return err
	}
	destination, err := authorizeDuplicate(r, d.Record, collectionID, parentID)
	if err != nil {
		return err
	}
	if !titleSet {
		title = d.GetString("title")
	}
	if !publishSet {
		publishNow = d.GetString("publishedAt") != ""
	}

	// Every duplicate gets its id and urlId before any content is written,
	// so links between the duplicated documents point at the copies.
	refs := map[string]content.DocumentReference{}
	root, err := h.duplicateTree(r, d.Record, title, recursive, refs)
	if err != nil {
		return err
	}
	if err := h.duplicateContent(r, root, refs); err != nil {
		return err
	}

	var ids []string
	err = app.RunInTransaction(func(tx core.App) error {
		var create func(item *duplicateItem, parentID string) error
		create = func(item *duplicateItem, parentID string) error {
			d, err := newDocument(tx, r, fields{}, &content.Updated{Content: item.content, Text: item.text})
			if err != nil {
				return err
			}
			o := item.original
			metadata := map[string]any{}
			_ = o.UnmarshalJSONField("sourceMetadata", &metadata)
			metadata["originalDocumentId"] = o.Id
			d.Id = item.id
			d.Load(map[string]any{
				"urlId":               item.urlID,
				"title":               item.title,
				"outlineCollectionId": destination,
				"parentDocumentId":    parentID,
				"icon":                o.GetString("icon"),
				"color":               o.GetString("color"),
				"fullWidth":           o.GetBool("fullWidth"),
				"preferences":         o.Get("preferences"),
				"sourceMetadata":      metadata,
			})
			// Published duplicates go first, so children are created last to
			// first to keep their order.
			index := 0
			if _, err := insert(r, tx, d, publishNow, &index); err != nil {
				return err
			}
			ids = append(ids, d.Id)
			for _, child := range item.children {
				if err := create(child, d.Id); err != nil {
					return err
				}
			}
			return nil
		}
		return create(root, parentID)
	})
	if err != nil {
		return err
	}

	recs, err := app.FindRecordsByIds(documentsName, ids)
	if err != nil {
		return err
	}
	slices.SortFunc(recs, func(a, b *core.Record) int { return slices.Index(ids, a.Id) - slices.Index(ids, b.Id) })
	docs, err := policy.LoadDocuments(app, r.Actor, recs, false)
	if err != nil {
		return err
	}
	data, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     map[string]any{"documents": data},
		"policies": policy.DocumentPolicies(r.Actor, docs),
	})
}

// authorizeDuplicate authorizes where the duplicate goes and returns its
// collection: a parent needs update and to be published, and fixes the
// collection; otherwise the duplicate needs createDocument on its
// collection, the requested one or the document's.
func authorizeDuplicate(r *service.Request, d *core.Record, collectionID, parentID string) (string, error) {
	app := r.E.App
	if parentID != "" {
		parent, err := load(r, app, parentID, "update", false)
		if err != nil {
			return "", err
		}
		if parent.GetString("publishedAt") == "" {
			return "", api.InvalidRequestError("Cannot duplicate document inside a draft")
		}
		parentCollection := parent.GetString("outlineCollectionId")
		if collectionID != "" && collectionID != parentCollection {
			return "", api.InvalidRequestError("collectionId must match the collection of the parent document")
		}
		return liveCollection(app, parentCollection)
	}
	if collectionID != "" {
		c, err := collections.Load(r, app, collectionID, "createDocument", false)
		if err != nil {
			return "", err
		}
		return c.Id, nil
	}
	// A document without a collection is duplicated without a check.
	rec, err := collections.Find(app, d.GetString("outlineCollectionId"), false)
	if err != nil || rec == nil {
		return "", err
	}
	return rec.Id, authorizeCollection(r, app, rec, "createDocument")
}

// liveCollection returns id if it names a live collection, else "".
func liveCollection(app core.App, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	rec, err := collections.Find(app, id, false)
	if err != nil || rec == nil {
		return "", err
	}
	return rec.Id, nil
}

// duplicateTree assigns the duplicate of d and, when recursive, of its
// children, registering each in refs by the original's id and urlId.
// Children are the published ones and the actor's drafts with d's archived
// state, last to first in the collection's order.
func (h *handlers) duplicateTree(r *service.Request, d *core.Record, title string, recursive bool, refs map[string]content.DocumentReference) (*duplicateItem, error) {
	item := &duplicateItem{original: d, id: uuid.NewString(), urlID: urls.NewURLID(), title: title}
	ref := content.DocumentReference{ID: item.id, Path: urls.DocumentPath(title, item.urlID)}
	refs[d.Id] = ref
	refs[d.GetString("urlId")] = ref
	if !recursive {
		return item, nil
	}

	archived := dbx.NewExp("[[documents.archivedAt]] = ''")
	if d.GetString("archivedAt") != "" {
		archived = dbx.NewExp("[[documents.archivedAt]] != ''")
	}
	q := query{
		where: []dbx.Expression{
			dbx.HashExp{"documents.parentDocumentId": d.Id},
			archived,
			dbx.Or(isPublished, dbx.HashExp{"documents.createdById": r.Actor.ID()}),
		},
		includeDrafts: true,
	}
	var children []*core.Record
	if err := r.E.App.RecordQuery(documentsName).AndWhere(q.conditions(r.Actor)).All(&children); err != nil {
		return nil, err
	}
	order := map[string]int{}
	if c, err := collections.Find(r.E.App, d.GetString("outlineCollectionId"), false); err != nil {
		return nil, err
	} else if c != nil {
		if node := findNode(structureOf(c), d.Id); node != nil {
			for i, n := range node.Children {
				order[n.ID] = i
			}
		}
	}
	position := func(rec *core.Record) int {
		if i, ok := order[rec.Id]; ok {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(children, func(a, b *core.Record) int { return position(a) - position(b) })
	slices.Reverse(children)
	for _, child := range children {
		c, err := h.duplicateTree(r, child, child.GetString("title"), true, refs)
		if err != nil {
			return nil, err
		}
		item.children = append(item.children, c)
	}
	return item, nil
}

// duplicateContent sets the content of every duplicate in the tree: the
// original's, without comments and with references to the duplicated
// documents replaced, and its markdown text from the sidecar.
func (h *handlers) duplicateContent(r *service.Request, item *duplicateItem, refs map[string]content.DocumentReference) error {
	data, err := present.DocumentData(r.Ctx, h.deps.Content, item.original)
	if err != nil {
		return err
	}
	if data, err = content.RemoveMarks(data, "comment"); err != nil {
		return err
	}
	if item.content, err = content.ReplaceDocumentReferences(data, refs); err != nil {
		return err
	}
	if item.text, err = h.deps.Content.ProsemirrorToMarkdown(r.Ctx, item.content, ""); err != nil {
		return err
	}
	for _, child := range item.children {
		if err := h.duplicateContent(r, child, refs); err != nil {
			return err
		}
	}
	return nil
}
