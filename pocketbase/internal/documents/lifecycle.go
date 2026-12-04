package documents

import (
	"database/sql"
	"errors"
	"math"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// publishedFilter selects the documents of the default scope among a
// document's descendants: published and not templates.
const publishedFilter = "documents.publishedAt != '' AND documents.template = 0"

// writeDocument loads the document for action in a transaction, runs
// write, and responds with the document as it was committed.
func writeDocument(r *service.Request, id, action string, withDeleted bool, write func(tx core.App, d *policy.Document) error) error {
	var docID string
	err := r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := Load(r, tx, id, action, withDeleted)
		if err != nil {
			return err
		}
		docID = d.Id
		return write(tx, d)
	})
	if err != nil {
		return err
	}
	return respondDocument(r, docID, false)
}

// readReason reads an optional deprecation reason, set when sent (null
// as "").
func readReason(b api.Body, key string) (reason string, set bool, err error) {
	if !b.Has(key) {
		return "", false, nil
	}
	reason, err = collections.ReadReason(b, key)
	return reason, err == nil, err
}

// now is a timestamp as PocketBase stores dates.
func now() string { return types.NowDateTime().String() }

// touch records the actor as the document's last modifier.
func touch(r *service.Request, d *core.Record) {
	d.Set("lastModifiedById", r.Actor.ID())
}

// updateDescendants changes the document's descendants matching where in
// bulk, without their hooks, and returns their ids.
func updateDescendants(r *service.Request, tx core.App, d *core.Record, where string, params dbx.Params) ([]string, error) {
	ids, err := childDocumentIDs(tx, d.Id, where)
	if err != nil || len(ids) == 0 {
		return ids, err
	}
	return ids, collections.UpdateDocuments(r, tx, dbx.In("id", list.ToInterfaceSlice(ids)...), params)
}

// authorizeCollection authorizes an action on a collection record.
func authorizeCollection(r *service.Request, tx core.App, rec *core.Record, action string) error {
	c, err := policy.LoadCollection(tx, r.Actor, rec)
	if err != nil {
		return err
	}
	if !policy.CanCollection(r.Actor, action, c) {
		return api.AuthorizationError()
	}
	return nil
}

// readNonNegativeInt reads an optional integer that must be at least 0,
// with zod's messages for int().nonnegative().
func readNonNegativeInt(b api.Body, key string) (*int, error) {
	v, ok, err := api.Get[float64](b, key)
	if err != nil || !ok {
		return nil, err
	}
	if v < 0 {
		return nil, api.ValidationError("%s: Too small: expected number to be >=0", key)
	}
	if v != float64(int(v)) {
		return nil, api.ValidationError("%s: Invalid input: expected int, received number", key)
	}
	i := int(v)
	return &i, nil
}

// --- documents.archive -----------------------------------------------------

func (h *handlers) archive(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	reason, reasonSet, err := readReason(b, "reason")
	if err != nil {
		return err
	}

	// documents.archive finds the document with rejectOnEmpty, so a missing
	// one is not found rather than forbidden.
	rec, err := Find(r.E.App, id, false)
	if err != nil {
		return err
	}
	if rec == nil || rec.GetBool("template") {
		return api.NotFoundError()
	}
	return writeDocument(r, id, "archive", false, func(tx core.App, d *policy.Document) error {
		if reasonSet {
			d.Set("deprecatedReason", reason)
		}
		return archive(r, tx, d.Record)
	})
}

// archive is Document.archiveWithCtx: the document is archived with its
// published descendants, and leaves the structure (see updateStructure).
// Descendants are archived in bulk, without the save hooks Outline runs
// for each of them.
func archive(r *service.Request, tx core.App, d *core.Record) error {
	archivedAt := now()
	if _, err := updateDescendants(r, tx, d, publishedFilter, dbx.Params{"archivedAt": archivedAt}); err != nil {
		return err
	}
	d.Set("archivedAt", archivedAt)
	touch(r, d)
	return tx.WithContext(r.Audited(reqctx.EventOptions{Name: "archive"})).Save(d)
}

// --- documents.delete ------------------------------------------------------

func (h *handlers) delete(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	permanent, err := b.Bool("permanent", false)
	if err != nil {
		return err
	}
	reason, reasonSet, err := readReason(b, "reason")
	if err != nil {
		return err
	}
	if permanent {
		if err := h.permanentDelete(r, id); err != nil {
			return err
		}
		return api.OK(r.E, map[string]any{"success": true})
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := Load(r, tx, id, "delete", false)
		if err != nil {
			return err
		}
		if reasonSet {
			d.Set("deprecatedReason", reason)
		}
		return destroy(r, tx, d)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// destroy is Document.destroyWithCtx: a document in a collection that is
// not archived, or whose collection is archived too, is deleted with its
// descendants (Collection.deleteDocument); others, including documents
// without a collection, are deleted alone. Descendants are deleted in bulk
// with their pins; the document's own save removes its pins and its node
// (see removePins and updateStructure).
func destroy(r *service.Request, tx core.App, d *policy.Document) error {
	deletedAt := now()
	cascade := false
	if collectionID := d.GetString("outlineCollectionId"); collectionID != "" {
		cascade = d.GetString("archivedAt") == ""
		if !cascade {
			c, err := records.FindByPk(tx, "collections", collectionID, true)
			if err != nil {
				return err
			}
			cascade = c != nil && c.GetString("archivedAt") != ""
		}
	}
	if cascade {
		ids, err := childDocumentIDs(tx, d.Id, "")
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			in := dbx.In("documentId", list.ToInterfaceSlice(ids)...)
			if err := collections.DeletePins(r, tx, in); err != nil {
				return err
			}

			// Each descendant's paranoid destroy records who deleted it but,
			// unlike the document itself, not a new lastModifiedById.
			params := dbx.Params{"deletedAt": deletedAt, "deletedById": r.Actor.ID(), "updatedAt": deletedAt}
			if _, err := tx.DB().Update(documentsName, params, dbx.In("id", list.ToInterfaceSlice(ids)...)).Execute(); err != nil {
				return err
			}
		}
	}
	d.Set("deletedAt", deletedAt)
	touch(r, d.Record)
	event := reqctx.EventOptions{Name: "delete", Data: map[string]any{"title": d.GetString("title")}}
	return tx.WithContext(r.Audited(event)).Save(d.Record)
}

// Destroy is Document.destroyWithCtx for work outside the documents
// endpoints, such as deleting an import: see destroy.
func Destroy(r *service.Request, tx core.App, d *core.Record) error {
	return destroy(r, tx, &policy.Document{Record: d})
}

// --- documents.unpublish ---------------------------------------------------

func (h *handlers) unpublish(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	detach, err := b.Bool("detach", false)
	if err != nil {
		return err
	}
	return writeDocument(r, id, "unpublish", false, func(tx core.App, d *policy.Document) error {
		return unpublish(r, tx, d.Record, detach)
	})
}

// unpublish is Document.unpublishWithCtx: a document without live children
// becomes a draft of the actor and its public shares stop being published.
// detach also takes it out of its collection.
func unpublish(r *service.Request, tx core.App, d *core.Record, detach bool) error {
	if d.GetString("publishedAt") == "" {
		return nil
	}
	var children []string
	err := tx.DB().Select("id").From(documentsName).
		Where(dbx.HashExp{"parentDocumentId": d.Id, "deletedAt": "", "archivedAt": ""}).
		Limit(1).Column(&children)
	if err != nil {
		return err
	}
	if len(children) > 0 {
		return api.InvalidRequestError("Cannot unpublish document with child documents")
	}
	d.Set("createdById", r.Actor.ID())
	touch(r, d)
	d.Set("publishedAt", "")
	if detach {
		d.Set("outlineCollectionId", "")
		d.Set("parentDocumentId", "")
	}

	var shares []*core.Record
	err = tx.RecordQuery("shares").
		AndWhere(dbx.HashExp{"documentId": d.Id, "published": true, "revokedAt": ""}).All(&shares)
	if err != nil {
		return err
	}
	for _, s := range shares {
		s.Set("published", false)
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(s); err != nil {
			return err
		}
	}
	return tx.WithContext(r.Audited(reqctx.EventOptions{Name: "unpublish", Data: map[string]any{"title": d.GetString("title")}})).Save(d)
}

// --- documents.restore -----------------------------------------------------

func (h *handlers) restore(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}
	revisionID, err := b.OptionalUUID("revisionId")
	if err != nil {
		return err
	}
	// The sidecar restores a revision before the transaction, so SQLite's
	// write lock is not held while it runs. When the document changed
	// meanwhile, such as the collaboration server creating its first
	// state, the restore starts again from the new state, as Node waits
	// for the row lock and reads the state under it.
	return retryWhileChanged("Document was modified during the restore", func() error {
		var restored *restoredRevision
		if revisionID != "" {
			if restored, err = h.restoreRevision(r, id, revisionID); err != nil {
				return err
			}
			if restored != nil {
				// Later reads use the document's id rather than a slug.
				id = restored.base.Id
			}
		}
		return writeDocument(r, id, "read", true, func(tx core.App, d *policy.Document) error {
			if d.IsActive() {
				if !policy.CanDocument(r.Actor, "update", d) {
					return api.AuthorizationError()
				}
				if revisionID == "" {
					return api.ParamRequiredError("revisionId is required")
				}
				if restored == nil || changedSince(restored.base, d.Record) {
					return errDocumentChanged
				}
				restored.apply(d.Record)
				return tx.WithContext(r.Audited(reqctx.EventOptions{Name: "restore"})).Save(d.Record)
			}
			return restore(r, tx, d, collectionID)
		})
	})
}

// maxAttempts bounds how often documents.restore and documents.update
// start again when the document changes while the sidecar restores a
// revision or applies text.
const maxAttempts = 3

// errDocumentChanged starts a restore or update again.
var errDocumentChanged = errors.New("document changed while the sidecar ran")

// retryWhileChanged runs attempt again while it returns errDocumentChanged,
// up to maxAttempts times, then refuses with a conflict.
func retryWhileChanged(conflict string, attempt func() error) error {
	for range maxAttempts {
		if err := attempt(); !errors.Is(err, errDocumentChanged) {
			return err
		}
	}
	return api.DocumentConflictError(conflict)
}

// restoredRevision is a document restored to a revision, as
// Document.restoreFromRevision builds it, and the document it was built
// from.
type restoredRevision struct {
	base     *core.Record
	revision *core.Record
	out      *content.Updated
}

// restoreRevision is documentRestorer for an active document: it checks
// that the actor may update it and that the revision is one of its own,
// then restores its content and state in the sidecar. It returns nil when
// the document is archived or deleted, which restores the document itself.
func (h *handlers) restoreRevision(r *service.Request, id, revisionID string) (*restoredRevision, error) {
	d, err := Load(r, r.E.App, id, "read", true)
	if err != nil {
		return nil, err
	}
	if !d.IsActive() {
		return nil, nil
	}
	if !policy.CanDocument(r.Actor, "update", d) {
		return nil, api.AuthorizationError()
	}
	rev, err := records.FindByPk(r.E.App, "revisions", revisionID, false)
	if err != nil {
		return nil, err
	}
	if rev == nil {
		return nil, api.NotFoundError()
	}

	// The document's "restore" policy on the revision.
	if rev.GetString("documentId") != d.Id {
		return nil, api.AuthorizationError()
	}
	source := content.RevisionSource{Content: storedContent(rev)}
	if source.Content == nil {
		source.Text = rev.GetString("text")
	}
	out, err := h.deps.Content.RestoreRevision(r.Ctx, content.RevisionRestore{State: d.GetString("state"), Revision: source})
	if err != nil {
		return nil, err
	}
	return &restoredRevision{base: d.Record, revision: rev, out: out}, nil
}

// apply sets the restored content, text and state, and the revision's
// title, icon and color.
func (rr *restoredRevision) apply(d *core.Record) {
	d.Set("content", types.JSONRaw(rr.out.Content))
	d.Set("text", rr.out.Text)

	// Without state before, the sidecar returns none.
	d.Set("state", rr.out.State)
	for _, key := range []string{"title", "icon", "color"} {
		d.Set(key, rr.revision.GetString(key))
	}
}

// restore is documentRestorer for an archived or deleted document: it goes
// back to its collection, or to collectionID, which the actor must be able
// to add documents to.
func restore(r *service.Request, tx core.App, d *policy.Document, collectionID string) error {
	action := "unarchive"
	if d.IsDeleted() {
		action = "restore"
	}
	if !policy.CanDocument(r.Actor, action, d) {
		return api.AuthorizationError()
	}
	sourceID := d.GetString("outlineCollectionId")
	if collectionID == "" {
		collectionID = sourceID
	}
	dest, err := records.FindByPk(tx, "collections", collectionID, false)
	if err != nil {
		return err
	}
	if dest == nil || dest.GetString("archivedAt") != "" {
		return api.ValidationError("Unable to restore, the collection may have been deleted or archived")
	}
	if err := authorizeCollection(r, tx, dest, "updateDocument"); err != nil {
		return err
	}
	if sourceID != "" && sourceID != dest.Id {
		src, err := records.FindByPk(tx, "collections", sourceID, true)
		if err != nil {
			return err
		}
		if src == nil {
			return api.AuthorizationError()
		}
		if err := authorizeCollection(r, tx, src, "updateDocument"); err != nil {
			return err
		}
		if nodes, removed, _ := removeNode(Structure(src), d.Id); removed != nil {
			if err := saveStructure(r.Ctx, tx, src, nodes); err != nil {
				return err
			}
		}
	}
	return restoreTo(r, tx, d.Record, dest)
}

// restoreTo is Document.restoreTo: the document, and the descendants
// archived with it, return to the active collection c. A parent that is no
// longer an active published document of c is dropped.
func restoreTo(r *service.Request, tx core.App, d, c *core.Record) error {
	if parentID := d.GetString("parentDocumentId"); parentID != "" {
		parent, err := Find(tx, parentID, false)
		if err != nil {
			return err
		}
		if parent == nil || !inStructure(parent) || parent.GetString("outlineCollectionId") != c.Id {
			d.Set("parentDocumentId", "")
		}
	}
	if d.GetString("publishedAt") != "" {
		nodes := Structure(c)
		if findNode(nodes, d.Id) == nil {
			node, err := navigationNode(tx, d, true)
			if err != nil {
				return err
			}
			if err := saveStructure(r.Ctx, tx, c, insertNode(nodes, d.GetString("parentDocumentId"), node, nil)); err != nil {
				return err
			}
		}
	}

	if d.GetString("deletedAt") != "" {
		// The documents' update hook clears the deleting user.
		d.Set("deletedAt", "")
		d.Set("deprecatedReason", "")
		d.Set("outlineCollectionId", c.Id)
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{Name: "restore"})).Save(d); err != nil {
			return err
		}
	}
	if d.GetString("archivedAt") == "" {
		return nil
	}
	params := dbx.Params{"archivedAt": "", "deprecatedReason": "", "outlineCollectionId": c.Id}
	if _, err := updateDescendants(r, tx, d, publishedFilter, params); err != nil {
		return err
	}
	d.Set("archivedAt", "")
	d.Set("deprecatedReason", "")
	d.Set("outlineCollectionId", c.Id)
	touch(r, d)
	return tx.WithContext(r.Audited(reqctx.EventOptions{Name: "unarchive"})).Save(d)
}

// --- documents.move --------------------------------------------------------

func (h *handlers) move(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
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
	var index *int
	if b.Set("index") {
		v, _, err := api.Get[float64](b, "index")
		if err != nil {
			return err
		}
		if v < 0 {
			return api.ValidationError("index: Too small: expected number to be >=0")
		}

		// The schema takes any number from 0, and Array.splice truncates a
		// fractional index and appends past the end.
		i := int(min(v, math.MaxInt32))
		index = &i
	}
	var (
		moved   []string
		changed bool
	)
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := Load(r, tx, id, "move", false)
		if err != nil {
			return err
		}
		var target *core.Record
		switch {
		case parentID != "":
			parent, err := Load(r, tx, parentID, "update", false)
			if err != nil {
				return err
			}
			if parent.GetString("publishedAt") == "" {
				return api.InvalidRequestError("Cannot move document inside a draft")
			}
			if parent.Collection == nil {
				return api.AuthorizationError()
			}
			parentID, target = parent.Id, parent.Collection.Record
		case collectionID != "":
			c, err := collections.Load(r, tx, collectionID, "updateDocument", false)
			if err != nil {
				return err
			}
			target = c.Record
		default:
			return api.InvalidRequestError("collectionId is required to move a document")
		}
		moved, changed, err = move(r, tx, d.Record, target, parentID, index)
		return err
	})
	if err != nil {
		return err
	}

	var recs []*core.Record
	err = r.E.App.RecordQuery(documentsName).
		AndWhere(dbx.In("id", list.ToInterfaceSlice(moved)...)).
		AndWhere(dbx.HashExp{"deletedAt": ""}).All(&recs)
	if err != nil {
		return err
	}
	docs, err := policy.LoadDocuments(r.E.App, r.Actor, recs, false)
	if err != nil {
		return err
	}
	sortByIDs(docs, moved)
	data, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	policies := []policy.Policy{}
	if changed {
		policies = policy.DocumentPolicies(r.Actor, docs)
	}
	return api.OK(r.E, map[string]any{
		// collections is kept for backwards compatibility.
		"data":     map[string]any{"documents": data, "collections": []any{}},
		"policies": policies,
	})
}

// move is documentMover: the document, with its subtree, moves to the
// collection c under parentID at index (appended when nil). With no
// collection (nil c) it leaves its collection, and its published
// descendants are put under parentID. It returns the ids of the moved
// documents (the descendants when the collection changed, then the
// document) and whether the collection changed.
func move(r *service.Request, tx core.App, d, c *core.Record, parentID string, index *int) ([]string, bool, error) {
	previousID, previousParent := d.GetString("outlineCollectionId"), d.GetString("parentDocumentId")
	collectionID := ""
	if c != nil {
		collectionID = c.Id
	}
	changed := collectionID != previousID
	collectionIDs := []string{}

	var current *core.Record
	if previousID != "" {
		var err error
		if current, err = records.FindByPk(tx, "collections", previousID, true); err != nil {
			return nil, false, err
		}
	}
	d.Set("outlineCollectionId", collectionID)
	d.Set("parentDocumentId", parentID)
	touch(r, d)

	if d.GetString("publishedAt") != "" {
		var (
			nodes   []Node
			removed *Node
			from    int
		)
		if c != nil {
			nodes = Structure(c)
		}
		if current != nil {
			var currentNodes []Node
			currentNodes, removed, from = removeNode(Structure(current), d.Id)
			if !changed {
				nodes = currentNodes
			} else if err := saveStructure(r.Ctx, tx, current, currentNodes); err != nil {
				return nil, false, err
			}
		}
		if c != nil {
			node := Node{}
			if removed != nil {
				node = *removed
			} else {
				var err error
				if node, err = navigationNode(tx, d, false); err != nil {
					return nil, false, err
				}
			}

			// Reordering within the same parent shifts the later siblings
			// once the document is removed.
			if index != nil && !changed && previousParent == parentID && from < *index {
				i := *index - 1
				index = &i
			}
			if findNode(nodes, d.Id) == nil {
				nodes = insertNode(nodes, parentID, node, index)
			}
			if err := saveStructure(r.Ctx, tx, c, nodes); err != nil {
				return nil, false, err
			}
		}
	} else if c != nil && c.GetString("ownerId") != "" {
		// A personal collection has no drafts, so a draft moved into it is
		// published.
		if err := publish(r, tx, d, c, index); err != nil {
			return nil, false, err
		}
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{Name: "publish"})).Save(d); err != nil {
			return nil, false, err
		}
	}

	// documentMover lists the previous collection once the document is
	// published, which includes a draft that the move published.
	if current != nil && d.GetString("publishedAt") != "" {
		collectionIDs = append(collectionIDs, current.Id)
	}

	var moved []string
	if changed {
		var err error
		if c != nil {
			if moved, err = updateDescendants(r, tx, d, "", dbx.Params{"outlineCollectionId": c.Id}); err != nil {
				return nil, false, err
			}
			collectionIDs = append(collectionIDs, c.Id)
		} else {
			// The document becomes a draft, and its published descendants
			// take its place (Document.update, which keeps to the default
			// scope and sets no last editor).
			d.Set("publishedAt", "")
			if moved, err = childDocumentIDs(tx, d.Id, ""); err != nil {
				return nil, false, err
			}
			if len(moved) > 0 {
				where := dbx.And(dbx.In("id", list.ToInterfaceSlice(moved)...), dbx.NewExp(publishedFilter))
				if _, err := tx.DB().Update(documentsName, dbx.Params{"parentDocumentId": parentID, "updatedAt": now()}, where).Execute(); err != nil {
					return nil, false, err
				}
			}
		}

		// Pins of the moved documents to the previous collection go, and
		// all of their pins when they move to a personal collection, which
		// shows no pins.
		var pins dbx.Expression = dbx.In("documentId", list.ToInterfaceSlice(append([]string{d.Id}, moved...))...)
		if c == nil || c.GetString("ownerId") == "" {
			pins = dbx.And(pins, dbx.HashExp{"outlineCollectionId": previousID})
		}
		if err := collections.DeletePins(r, tx, pins); err != nil {
			return nil, false, err
		}
	}
	moved = append(moved, d.Id)
	event := reqctx.EventOptions{Name: "move", Data: map[string]any{"collectionIds": collectionIDs, "documentIds": moved}}
	return moved, changed, tx.WithContext(r.Audited(event)).Save(d)
}

// Move is documentMover for work outside the documents endpoints, such as
// deleting an import: the document, with its subtree, goes last under
// parentID (or at the root) of the collection c. See move.
func Move(r *service.Request, tx core.App, d, c *core.Record, parentID string) error {
	_, _, err := move(r, tx, d, c, parentID, nil)
	return err
}

// publish is Document.publish for a draft: it joins the structure of the
// collection c at index (appended when nil), under its parent when the
// parent is in c, and gets the parent's memberships. The caller saves it.
func publish(r *service.Request, tx core.App, d, c *core.Record, index *int) error {
	nodes, added, err := publishInto(r, tx, d, c, Structure(c), index)
	if err != nil || !added {
		return err
	}
	return saveStructure(r.Ctx, tx, c, nodes)
}

// publishInto is publish into the structure nodes of c, which it returns
// with the document added, and whether it was added, without saving c:
// a caller publishing many documents into c saves the structure once.
func publishInto(r *service.Request, tx core.App, d, c *core.Record, nodes []Node, index *int) ([]Node, bool, error) {
	if d.GetString("outlineCollectionId") == "" {
		d.Set("outlineCollectionId", c.Id)
	}
	parentID := d.GetString("parentDocumentId")
	if parentID != "" {
		// A deleted parent is not found, as findByPk is paranoid.
		var parentCollection string
		err := tx.DB().Select("outlineCollectionId").From(documentsName).
			Where(dbx.HashExp{"id": parentID, "deletedAt": ""}).Limit(1).Row(&parentCollection)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, false, err
		}
		if parentCollection != c.Id {
			parentID = ""
			d.Set("parentDocumentId", "")
		}
	}
	added := findNode(nodes, d.Id) == nil
	if added {
		node, err := navigationNode(tx, d, false)
		if err != nil {
			return nil, false, err
		}
		nodes = insertNode(nodes, parentID, node, index)
	}
	if parentID != "" {
		if err := CopyMemberships(r.Ctx, tx, parentID, d.Id); err != nil {
			return nil, false, err
		}
	}
	d.Set("publishedAt", now())
	return nodes, added, nil
}
