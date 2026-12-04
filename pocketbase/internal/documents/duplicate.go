package documents

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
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

	// seed, when set, makes the ids and urlIds of the duplicates the same
	// in every run with that seed (stableIDs), and the duplicates that
	// exist already are not made again. A retried task then picks up where
	// it stopped, and the links that its earlier run wrote to documents it
	// had yet to duplicate point at their duplicates.
	seed string
}

// duplicateItem is a document to duplicate, with what its duplicate gets.
type duplicateItem struct {
	original  *core.Record
	id, urlID string
	title     string
	parentID  string
	publish   bool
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
	var add func(d *core.Record, title, parentID string, publish bool, siblings []Node) error
	add = func(d *core.Record, title, parentID string, publish bool, siblings []Node) error {
		item := &duplicateItem{original: d, id: uuid.NewString(), urlID: urls.NewURLID(), title: title, parentID: parentID, publish: publish}
		if opts.seed != "" {
			item.id, item.urlID = stableIDs(h.deps.SecretKey, opts.seed, d.Id)
		}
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
		for _, child := range recs {
			if err := add(child, child.GetString("title"), item.id, publish, children); err != nil {
				return err
			}
		}
		return nil
	}
	structures := map[string][]Node{}
	var starts []int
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
		starts = append(starts, len(items))
		if err := add(d, title, root.parentID, publish, structures[collectionID]); err != nil {
			return nil, err
		}
	}
	var done map[string]bool
	if opts.seed != "" {
		var err error
		if done, err = existingIDs(app, items); err != nil {
			return nil, err
		}
	}

	// Whole trees are written together, in transactions of about
	// duplicateBatchSize documents, so a large duplication does not hold
	// SQLite's only writer throughout, and only one batch's content is in
	// memory at a time.
	var created, batch []*core.Record
	var pending []*duplicateItem

	// relink are the published duplicates written in an earlier
	// transaction than the last, from a previous run too, and written those
	// of the last one so far.
	var relink, written []string
	for _, item := range items {
		if done[item.id] && item.publish {
			relink = append(relink, item.id)
		}
	}
	for i, start := range starts {
		end := len(items)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		for _, item := range items[start:end] {
			if !done[item.id] {
				pending = append(pending, item)
			}
		}
		if len(pending) == 0 || (len(pending) < duplicateBatchSize && i+1 < len(starts)) {
			continue
		}
		var err error
		if batch, err = h.writeDuplicates(r, app, pending, refs, opts.collectionID); err != nil {
			return nil, err
		}
		relink, written = append(relink, written...), nil
		for _, item := range pending {
			if item.publish {
				written = append(written, item.id)
			}
		}
		created, pending = append(created, batch...), nil
	}
	if err := h.relinkDuplicates(r, app, relink, opts.collectionID); err != nil {
		return nil, err
	}
	return created, nil
}

// BacklinksProcessor is the name of the jobs of relationships'
// BacklinksProcessor, which imports this package. Their payload is the
// event.
const BacklinksProcessor = "BacklinksProcessor"

// relinkDuplicates queues BacklinksProcessor again for the published
// duplicates ids, which were written before the last transaction: when
// their documents.publish job ran, the duplicates they link to in a later
// transaction may not have existed yet, so their backlinks were not
// created. Only that processor runs, as the documents did not change.
func (h *handlers) relinkDuplicates(r *service.Request, app core.App, ids []string, collectionID string) error {
	if len(ids) == 0 {
		return nil
	}
	return app.RunInTransaction(func(tx core.App) error {
		for _, id := range ids {
			ev := events.Event{
				Name: "documents.publish", DocumentID: id, CollectionID: collectionID,
				TeamID: r.Actor.TeamID(), ActorID: r.Actor.ID(), CreatedAt: time.Now(),
			}
			if err := h.deps.Jobs.Enqueue(tx, BacklinksProcessor, ev); err != nil {
				return err
			}
		}
		return nil
	})
}

// duplicateBatchSize is about how many duplicates duplicateDocuments
// writes in one transaction.
const duplicateBatchSize = 100

// writeDuplicates creates the duplicates of items, whole trees in the order
// they are created, in one transaction. Those published go into the
// collection collectionID, whose structure is saved once.
func (h *handlers) writeDuplicates(r *service.Request, app core.App, items []*duplicateItem, refs map[string]content.DocumentReference, collectionID string) ([]*core.Record, error) {
	contents, err := h.duplicateContent(r.Ctx, app, items, refs)
	if err != nil {
		return nil, err
	}

	var created []*core.Record
	err = app.RunInTransaction(func(tx core.App) error {
		var (
			target *core.Record
			nodes  []Node
		)
		for i, item := range items {
			o := item.original
			icon, color, fullWidth := o.GetString("icon"), o.GetString("color"), o.GetBool("fullWidth")
			prefs := map[string]any{}
			_ = o.UnmarshalJSONField("preferences", &prefs)
			f := fields{title: &item.title, icon: &icon, color: &color, fullWidth: &fullWidth, preferences: prefs}
			d, err := newDocument(tx, r, f, &contents[i])
			if err != nil {
				return err
			}
			metadata := map[string]any{}
			_ = o.UnmarshalJSONField("sourceMetadata", &metadata)
			metadata["originalDocumentId"] = o.Id
			d.Id = item.id
			d.Load(map[string]any{
				"urlId":               item.urlID,
				"outlineCollectionId": collectionID,
				"parentDocumentId":    item.parentID,
				"sourceMetadata":      metadata,
			})
			if d, err = insertDraft(r, tx, d); err != nil {
				return err
			}
			if item.publish {
				if target == nil {
					if target, err = publishTarget(tx, d); err != nil {
						return err
					}
					nodes = Structure(target)
				}

				// Published duplicates go first among their siblings, which
				// are created last to first to keep their order.
				first := 0
				if nodes, _, err = publishInto(r, tx, d, target, nodes, &first); err != nil {
					return err
				}
				if err := savePublished(r, tx, d); err != nil {
					return err
				}
			}
			created = append(created, d)
		}
		if target != nil {
			return saveStructure(r.Ctx, tx, target, nodes)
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
	sel, err := withoutContent(app)
	if err != nil {
		return nil, err
	}
	var children []*core.Record
	if err := sel.AndWhere(q.conditions(r.Actor)).All(&children); err != nil {
		return nil, err
	}
	sortByStructure(children, nodes)
	slices.Reverse(children)
	return children, nil
}

// duplicateContent returns the content of every duplicate, in the order
// of items, made in parallel: the original's, without comments and with
// references to the duplicated documents replaced, and its markdown text
// from the sidecar. The originals' content is read here, as the documents
// to duplicate are loaded without it.
func (h *handlers) duplicateContent(ctx context.Context, app core.App, items []*duplicateItem, refs map[string]content.DocumentReference) ([]content.Updated, error) {
	ids := make([]any, len(items))
	for i, item := range items {
		ids[i] = item.original.Id
	}
	byID := make(map[string]*core.Record, len(items))
	for chunk := range slices.Chunk(ids, maxInValues) {
		var originals []*core.Record
		err := app.RecordQuery(documentsName).Select("documents.id", "documents.content", "documents.state", "documents.text").
			AndWhere(dbx.In("documents.id", chunk...)).All(&originals)
		if err != nil {
			return nil, err
		}
		for _, o := range originals {
			byID[o.Id] = o
		}
	}

	rewrites := []content.Rewrite{content.RemoveMarks("comment"), content.ReplaceDocumentReferences(refs)}
	out := make([]content.Updated, len(items))
	errs := make([]error, len(items))
	sem := make(chan struct{}, content.SidecarConcurrency)
	var wg sync.WaitGroup
	for i, item := range items {
		o := byID[item.original.Id]
		if o == nil {
			errs[i] = fmt.Errorf("duplicate: document %s not found", item.original.Id)
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			data, err := content.DocumentData(ctx, h.deps.Content, storedContent(o), o.GetString("state"), o.GetString("text"))
			if err == nil {
				out[i].Content, err = content.Apply(data, rewrites...)
			}
			if err == nil {
				out[i].Text, err = h.deps.Content.ProsemirrorToMarkdown(ctx, out[i].Content, content.MarkdownOptions{})
			}
			errs[i] = err
		})
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

// withoutContent queries the documents with every column but their
// content, its text and Y.js state, which duplicateContent reads.
func withoutContent(app core.App) (*dbx.SelectQuery, error) {
	c, err := app.FindCachedCollectionByNameOrId(documentsName)
	if err != nil {
		return nil, err
	}
	var columns []string
	for _, name := range c.Fields.FieldNames() {
		if !slices.Contains([]string{"content", "text", "state"}, name) {
			columns = append(columns, documentsName+"."+name)
		}
	}
	return app.RecordQuery(documentsName).Select(columns...), nil
}

// duplicateCollectionDocuments is DuplicateCollectionDocumentsTask: the
// published top-level documents of the original collection that the actor
// can read and that are not archived are duplicated with their published
// children into the new collection, as the actor. They are duplicated as
// one unit, so that links between different trees point at the copies.
// Nothing happens once the new collection is no longer active, or the
// original or the actor is gone.
//
// Unlike Outline, which writes every copy in one transaction, whole trees
// are written in transactions of about duplicateBatchSize documents, and
// the copies' ids derive from the job key, so a retry, after a failure
// between transactions or a crash before the job was deleted, makes only
// the copies that are missing.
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
	sel, err := withoutContent(app)
	if err != nil {
		return err
	}
	var docs []*core.Record
	if err := sel.AndWhere(roots.conditions(r.Actor)).All(&docs); err != nil || len(docs) == 0 {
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
	opts := duplicateOptions{collectionID: c.Id, recursive: true, seed: p.JobKey()}
	_, err = h.duplicateDocuments(r, app, items, opts)
	return err
}

// stableIDs are the id and urlId of the duplicate of the document
// originalID in a run seeded with seed: the same in every such run. They
// are keyed with the server's secret, as documents.create accepts an id: a
// user who could work them out could create a document with one first,
// which the run would then take for its duplicate.
func stableIDs(secret, seed, originalID string) (string, string) {
	id := uuid.NewHash(hmac.New(sha256.New, []byte(secret)), uuid.NameSpaceURL, []byte(seed+"/"+originalID), 5).String()
	return id, urls.URLIDFrom(id)
}

// existingIDs are the ids of the items whose duplicate exists, deleted or
// not.
func existingIDs(app core.App, items []*duplicateItem) (map[string]bool, error) {
	ids := make([]any, len(items))
	for i, item := range items {
		ids[i] = item.id
	}
	done := map[string]bool{}
	for chunk := range slices.Chunk(ids, maxInValues) {
		var existing []string
		if err := app.DB().Select("id").From(documentsName).Where(dbx.In("id", chunk...)).Column(&existing); err != nil {
			return nil, err
		}
		for _, id := range existing {
			done[id] = true
		}
	}
	return done, nil
}

// maxInValues is the most values one IN list of the duplicator binds, well
// under SQLite's limit of 32766 variables a statement, which a collection
// with more documents would pass.
const maxInValues = 1000
