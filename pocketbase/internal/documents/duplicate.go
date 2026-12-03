package documents

import (
	"context"
	"errors"
	"slices"
	"sync"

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

// duplicateRoot is a document to duplicate, and where its duplicate goes.
type duplicateRoot struct {
	document *core.Record

	// title overrides the original's title when set.
	title *string

	// parentID is the parent of the duplicate.
	parentID string
}

// duplicateOptions are the duplicator's options for all of its roots.
type duplicateOptions struct {
	// collectionID is the duplicates' collection, or "" for none.
	collectionID string

	// publish overrides whether the duplicates are published, which is
	// otherwise whether their root is.
	publish *bool

	// recursive duplicates the roots' children too.
	recursive bool

	// drafts copies the actor's drafts among the children, as
	// documentDuplicator does for a root loaded with drafts (findByPk).
	// Without it only published children are copied, as for the roots of
	// DuplicateCollectionDocumentsTask, which findAllWithCtx loads with the
	// default scope.
	drafts bool
}

// duplicateItem is a document to duplicate, with what its duplicate gets.
// parent is the index of the item of its parent, or -1 for a root.
type duplicateItem struct {
	original  *core.Record
	id, urlID string
	title     string
	parent    int
	parentID  string
	publish   bool
	content   content.Data
	text      string
}

func (h *handlers) duplicate(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	root := duplicateRoot{}
	if title, ok, err := api.Get[string](b, "title"); err != nil {
		return err
	} else if ok {
		root.title = &title
	}
	opts := duplicateOptions{drafts: true}
	if opts.recursive, err = b.Bool("recursive", false); err != nil {
		return err
	}
	if publish, ok, err := api.Get[bool](b, "publish"); err != nil {
		return err
	} else if ok {
		opts.publish = &publish
	}
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}
	if root.parentID, err = b.OptionalUUID("parentDocumentId"); err != nil {
		return err
	}

	d, err := Load(r, r.E.App, id, "duplicate", false)
	if err != nil {
		return err
	}
	root.document = d.Record
	if opts.collectionID, err = authorizeDuplicate(r, d.Record, collectionID, root.parentID); err != nil {
		return err
	}
	recs, err := h.duplicateDocuments(r, r.E.App, []duplicateRoot{root}, opts)
	if err != nil {
		return err
	}
	docs, err := policy.LoadDocuments(r.E.App, r.Actor, recs, false)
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
	if collectionID != "" && parentID == "" {
		c, err := collections.Load(r, app, collectionID, "createDocument", false)
		if err != nil {
			return "", err
		}
		return c.Id, nil
	}
	action := "createDocument"
	source := d.GetString("outlineCollectionId")
	if parentID != "" {
		parent, err := Load(r, app, parentID, "update", false)
		if err != nil {
			return "", err
		}
		if parent.GetString("publishedAt") == "" {
			return "", api.InvalidRequestError("Cannot duplicate document inside a draft")
		}
		source = parent.GetString("outlineCollectionId")
		if collectionID != "" && collectionID != source {
			return "", api.InvalidRequestError("collectionId must match the collection of the parent document")
		}
		// update on the parent is enough.
		action = ""
	}
	// Without a collection, the duplicate needs no other check.
	c, err := collections.Find(app, source, false)
	if err != nil || c == nil {
		return "", err
	}
	if action != "" {
		return c.Id, authorizeCollection(r, app, c, action)
	}
	return c.Id, nil
}

// duplicateDocuments is documentDuplicator: it duplicates the roots and,
// when recursive, their children, and returns the duplicates in the order
// it created them. Every duplicate gets its id and urlId before any
// content is written, so links and mentions between the duplicated
// documents point at the copies. Comments are not duplicated.
func (h *handlers) duplicateDocuments(r *service.Request, app core.App, roots []duplicateRoot, opts duplicateOptions) ([]*core.Record, error) {
	refs := map[string]content.DocumentReference{}
	var items []*duplicateItem
	var add func(d *core.Record, title string, parent int, publish bool, siblings []Node) error
	add = func(d *core.Record, title string, parent int, publish bool, siblings []Node) error {
		item := &duplicateItem{original: d, id: uuid.NewString(), urlID: urls.NewURLID(), title: title, parent: parent, publish: publish}
		ref := content.DocumentReference{ID: item.id, Path: urls.DocumentPath(title, item.urlID)}
		refs[d.Id] = ref
		if urlID := d.GetString("urlId"); urlID != "" {
			refs[urlID] = ref
		}
		items = append(items, item)
		if !opts.recursive {
			return nil
		}
		var children []Node
		if node := findNode(siblings, d.Id); node != nil {
			children = node.Children
		}
		recs, err := childrenToDuplicate(r, app, d, children, opts.drafts)
		if err != nil {
			return err
		}
		index := len(items) - 1
		for _, child := range recs {
			if err := add(child, child.GetString("title"), index, publish, children); err != nil {
				return err
			}
		}
		return nil
	}
	structures := map[string][]Node{}
	for _, root := range roots {
		d := root.document
		collectionID := d.GetString("outlineCollectionId")
		if _, ok := structures[collectionID]; !ok && opts.recursive {
			c, err := collections.Find(app, collectionID, false)
			if err != nil {
				return nil, err
			}
			if c != nil {
				structures[collectionID] = Structure(c)
			}
		}
		title := d.GetString("title")
		if root.title != nil {
			title = *root.title
		}
		publish := d.GetString("publishedAt") != ""
		if opts.publish != nil {
			publish = *opts.publish
		}
		before := len(items)
		if err := add(d, title, -1, publish, structures[collectionID]); err != nil {
			return nil, err
		}
		items[before].parentID = root.parentID
	}
	if err := h.duplicateContent(r.Ctx, items, refs); err != nil {
		return nil, err
	}

	var created []*core.Record
	err := app.RunInTransaction(func(tx core.App) error {
		for _, item := range items {
			o := item.original
			icon, color, fullWidth := o.GetString("icon"), o.GetString("color"), o.GetBool("fullWidth")
			prefs := map[string]any{}
			_ = o.UnmarshalJSONField("preferences", &prefs)
			f := fields{title: &item.title, icon: &icon, color: &color, fullWidth: &fullWidth, preferences: prefs}
			d, err := newDocument(tx, r, f, &content.Updated{Content: item.content, Text: item.text})
			if err != nil {
				return err
			}
			metadata := map[string]any{}
			_ = o.UnmarshalJSONField("sourceMetadata", &metadata)
			metadata["originalDocumentId"] = o.Id
			parentID := item.parentID
			if item.parent >= 0 {
				parentID = items[item.parent].id
			}
			d.Id = item.id
			d.Load(map[string]any{
				"urlId":               item.urlID,
				"outlineCollectionId": opts.collectionID,
				"parentDocumentId":    parentID,
				"sourceMetadata":      metadata,
			})

			// Published duplicates go first among their siblings, which are
			// created last to first to keep their order.
			index := 0
			if d, err = insert(r, tx, d, item.publish, &index); err != nil {
				return err
			}
			created = append(created, d)
		}
		return nil
	})
	return created, err
}

// childrenToDuplicate returns the children of d that duplicating it copies:
// published ones, and the actor's drafts when drafts is set, archived when
// d is, last to first in the order of nodes, d's children in its
// collection's structure.
func childrenToDuplicate(r *service.Request, app core.App, d *core.Record, nodes []Node, drafts bool) ([]*core.Record, error) {
	archived := dbx.NewExp("[[documents.archivedAt]] = ''")
	if d.GetString("archivedAt") != "" {
		archived = dbx.NewExp("[[documents.archivedAt]] != ''")
	}
	q := query{where: []dbx.Expression{dbx.HashExp{"documents.parentDocumentId": d.Id}, archived}}

	// Without drafts, the default scope also leaves out trial imports. With
	// them, only the actor's own drafts are copied, narrower than the drafts
	// they can see as a member.
	if drafts {
		q.where = append(q.where, dbx.Or(isPublished, dbx.HashExp{"documents.createdById": r.Actor.ID()}))
		q.includeDrafts = true
	}
	var children []*core.Record
	if err := app.RecordQuery(documentsName).AndWhere(q.conditions(r.Actor)).All(&children); err != nil {
		return nil, err
	}
	sortByStructure(children, nodes)
	slices.Reverse(children)
	return children, nil
}

// duplicateContent sets the content of every duplicate, in parallel: the
// original's, without comments and with references to the duplicated
// documents replaced, and its markdown text from the sidecar.
func (h *handlers) duplicateContent(ctx context.Context, items []*duplicateItem, refs map[string]content.DocumentReference) error {
	rewrites := []content.Rewrite{content.RemoveMarks("comment"), content.ReplaceDocumentReferences(refs)}
	errs := make([]error, len(items))
	sem := make(chan struct{}, content.SidecarConcurrency)
	var wg sync.WaitGroup
	for i, item := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			o := item.original
			data, err := content.DocumentData(ctx, h.deps.Content, storedContent(o), o.GetString("state"), o.GetString("text"))
			if err == nil {
				item.content, err = content.Apply(data, rewrites...)
			}
			if err == nil {
				item.text, err = h.deps.Content.ProsemirrorToMarkdown(ctx, item.content, content.MarkdownOptions{})
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// duplicateCollectionDocuments is DuplicateCollectionDocumentsTask: the
// published top-level documents of the original collection that the actor
// can read and that are not archived are duplicated with their published
// children into the new collection, as the actor. They are duplicated as
// one unit, so that links between different trees point at the copies.
// Nothing happens once the new collection is no longer active, or the
// original or the actor is gone.
func (h *handlers) duplicateCollectionDocuments(ctx context.Context, app core.App, p collections.DuplicateDocumentsProps) error {
	c, err := collections.Find(app, p.CollectionID, false)
	if err != nil || c == nil || c.GetString("archivedAt") != "" {
		return err
	}
	original, err := collections.Find(app, p.OriginalCollectionID, false)
	if err != nil || original == nil {
		return err
	}
	r, err := taskRequest(ctx, app, p.ActorID, p.IP, false)
	if err != nil || r == nil {
		return err
	}

	// findAllWithCtx: the documents the actor can read.
	roots := query{where: []dbx.Expression{dbx.HashExp{"documents.outlineCollectionId": original.Id, "documents.parentDocumentId": "", "documents.archivedAt": ""}}}
	var docs []*core.Record
	if err := app.RecordQuery(documentsName).AndWhere(roots.conditions(r.Actor)).All(&docs); err != nil || len(docs) == 0 {
		return err
	}

	// Reversed, as each root goes first among the collection's top-level
	// documents.
	sortByStructure(docs, Structure(original))
	slices.Reverse(docs)
	items := make([]duplicateRoot, len(docs))
	for i, d := range docs {
		items[i] = duplicateRoot{document: d}
	}
	_, err = h.duplicateDocuments(r, app, items, duplicateOptions{collectionID: c.Id, recursive: true})
	return err
}
