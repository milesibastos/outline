package documents

import (
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// maxReasonLength is the longest deprecation reason.
const maxReasonLength = 500

// loadIn is load inside a transaction, with deleted documents found when
// withDeleted.
func loadIn(r *service.Request, tx core.App, id, action string, withDeleted bool) (*policy.Document, error) {
	rec, err := Find(tx, id, withDeleted)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, api.AuthorizationError()
	}
	docs, err := policy.LoadDocuments(tx, r.Actor, []*core.Record{rec}, withDeleted)
	if err != nil {
		return nil, err
	}
	if !policy.CanDocument(r.Actor, action, docs[0]) {
		return nil, api.AuthorizationError()
	}
	return docs[0], nil
}

// respondDocument presents a document with its policy, reloaded with the
// actor's memberships after a write.
func respondDocument(r *service.Request, id string, withDeleted bool) error {
	rec, err := Find(r.E.App, id, withDeleted)
	if err != nil {
		return err
	}
	if rec == nil {
		return api.NotFoundError()
	}
	docs, err := policy.LoadDocuments(r.E.App, r.Actor, []*core.Record{rec}, withDeleted)
	if err != nil {
		return err
	}
	data, err := r.Present.Document(r.Ctx, docs[0], present.DocumentOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": data, "policies": policy.DocumentPolicies(r.Actor, docs)})
}

// readReason reads an optional deprecation reason, trimmed; set reports
// whether it was sent.
func readReason(b api.Body) (reason string, set bool, err error) {
	if !b.Has("reason") {
		return "", false, nil
	}
	if reason, err = b.String("reason"); err != nil {
		return "", false, err
	}
	if len([]rune(reason)) > maxReasonLength {
		return "", false, api.ValidationError("reason: Too big: expected string to have <=%d characters", maxReasonLength)
	}
	return reason, true, nil
}

// now is a timestamp as PocketBase stores dates.
func now() string { return types.NowDateTime().String() }

// touch records the actor as the document's last modifier.
func touch(r *service.Request, d *core.Record) {
	d.Set("lastModifiedById", r.Actor.ID())
}

// removeFromStructure removes the document from its live collection's
// structure, returning the node removed and its index.
func removeFromStructure(r *service.Request, tx core.App, c *core.Record, id string) (*Node, int, error) {
	if c == nil {
		return nil, 0, nil
	}
	nodes, removed, index := removeNode(structureOf(c), id)
	return removed, index, saveStructure(r.Ctx, tx, c, nodes)
}

// publishedChildren are the document's children in the default scope:
// published, not templates, not deleted.
func publishedChildren(tx core.App, id string) ([]*core.Record, error) {
	var children []*core.Record
	err := tx.RecordQuery(documentsName).
		AndWhere(dbx.HashExp{"documents.parentDocumentId": id, "documents.deletedAt": ""}).
		AndWhere(published).All(&children)
	return children, err
}

// deletePins removes the pins of documents, with their events.
func deletePins(r *service.Request, tx core.App, documentIDs []string, where dbx.Expression) error {
	if len(documentIDs) == 0 {
		return nil
	}
	q := tx.RecordQuery("pins").AndWhere(dbx.In("documentId", list.ToInterfaceSlice(documentIDs)...))
	if where != nil {
		q.AndWhere(where)
	}
	var pins []*core.Record
	if err := q.All(&pins); err != nil {
		return err
	}
	for _, pin := range pins {
		if err := tx.DeleteWithContext(r.Audited(reqctx.EventOptions{}), pin); err != nil {
			return err
		}
	}
	return nil
}

// --- documents.archive -----------------------------------------------------

func (h *handlers) archive(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	reason, reasonSet, err := readReason(b)
	if err != nil {
		return err
	}
	var docID string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := loadIn(r, tx, id, "archive", false)
		if err != nil {
			return err
		}
		docID = d.Id
		if reasonSet {
			d.Set("deprecatedReason", reason)
		}
		return archive(r, tx, d.Record)
	})
	if err != nil {
		return err
	}
	return respondDocument(r, docID, false)
}

// archive is Document.archiveWithCtx: the document leaves its collection's
// structure and is archived with its published children.
func archive(r *service.Request, tx core.App, d *core.Record) error {
	c, err := liveCollection(tx, d)
	if err != nil {
		return err
	}
	if _, _, err := removeFromStructure(r, tx, c, d.Id); err != nil {
		return err
	}
	archivedAt := now()
	var archiveChildren func(parentID string) error
	archiveChildren = func(parentID string) error {
		children, err := publishedChildren(tx, parentID)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := archiveChildren(child.Id); err != nil {
				return err
			}
			child.Set("archivedAt", archivedAt)
			touch(r, child)
			if err := tx.SaveWithContext(reqctx.WithoutEvent(r.Ctx), child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := archiveChildren(d.Id); err != nil {
		return err
	}
	d.Set("archivedAt", archivedAt)
	touch(r, d)
	return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "archive"}), d)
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
	reason, reasonSet, err := readReason(b)
	if err != nil {
		return err
	}
	if permanent {
		// documentPermanentDeleter also removes attachments and the
		// document's other rows, which come with the trash endpoints.
		return api.InvalidRequestError("permanent deletion is not supported yet")
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := loadIn(r, tx, id, "delete", false)
		if err != nil {
			return err
		}
		if reasonSet {
			d.Set("deprecatedReason", reason)
		}
		return destroy(r, tx, d.Record, reqctx.EventOptions{Name: "delete", Data: map[string]any{"title": d.GetString("title")}})
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// destroy is Document.destroyWithCtx: a document that is not archived, or
// whose collection is archived too, leaves the structure and is deleted
// with its descendants (Collection.deleteDocument). Others are deleted
// alone. Deleting removes the pins of each document.
func destroy(r *service.Request, tx core.App, d *core.Record, event reqctx.EventOptions) error {
	deletedAt := now()
	if collectionID := d.GetString("outlineCollectionId"); collectionID != "" {
		c, err := records.FindByPk(tx, "collections", collectionID, true)
		if err != nil {
			return err
		}
		if d.GetString("archivedAt") == "" || (c != nil && c.GetString("archivedAt") != "") {
			if _, _, err := removeFromStructure(r, tx, c, d.Id); err != nil {
				return err
			}
			children, err := childDocumentIDs(tx, d.Id, "", false)
			if err != nil {
				return err
			}
			if err := softDelete(r, tx, children, deletedAt); err != nil {
				return err
			}
		}
	}
	if err := deletePins(r, tx, []string{d.Id}, nil); err != nil {
		return err
	}
	d.Set("deletedAt", deletedAt)
	d.Set("deletedById", r.Actor.ID())
	touch(r, d)
	return tx.SaveWithContext(r.Audited(event), d)
}

// softDelete is a paranoid destroy of documents: deletedAt and deletedById
// are set without the update hooks, and their pins are removed.
func softDelete(r *service.Request, tx core.App, ids []string, deletedAt string) error {
	if len(ids) == 0 {
		return nil
	}
	if err := deletePins(r, tx, ids, nil); err != nil {
		return err
	}
	_, err := tx.DB().Update(documentsName,
		dbx.Params{"deletedAt": deletedAt, "deletedById": r.Actor.ID()},
		dbx.In("id", list.ToInterfaceSlice(ids)...)).Execute()
	return err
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
	var docID string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := loadIn(r, tx, id, "unpublish", false)
		if err != nil {
			return err
		}
		docID = d.Id
		return unpublish(r, tx, d.Record, detach)
	})
	if err != nil {
		return err
	}
	return respondDocument(r, docID, false)
}

// unpublish is Document.unpublishWithCtx: the document becomes a draft of
// the actor, leaves its collection's structure, and its public shares stop
// being published. detach also takes it out of its collection.
func unpublish(r *service.Request, tx core.App, d *core.Record, detach bool) error {
	if d.GetString("publishedAt") == "" {
		return nil
	}
	children, err := childDocumentIDs(tx, d.Id, "documents.archivedAt = ''", false)
	if err != nil {
		return err
	}
	if len(children) > 0 {
		return api.InvalidRequestError("Cannot unpublish document with child documents")
	}
	c, err := liveCollection(tx, d)
	if err != nil {
		return err
	}
	if _, _, err := removeFromStructure(r, tx, c, d.Id); err != nil {
		return err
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
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), s); err != nil {
			return err
		}
	}
	return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "unpublish", Data: map[string]any{"title": d.GetString("title")}}), d)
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
	var docID string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := loadIn(r, tx, id, "read", true)
		if err != nil {
			return err
		}
		docID = d.Id
		if d.GetString("deletedAt") == "" && d.GetString("archivedAt") == "" {
			if !policy.CanDocument(r.Actor, "update", d) {
				return api.AuthorizationError()
			}
			if revisionID == "" {
				return api.ValidationError("revisionId is required")
			}
			// Restoring a revision rewrites the collaborative state, which
			// comes with documents.update.
			return api.InvalidRequestError("restoring a revision is not supported yet")
		}
		return restore(r, tx, d, collectionID)
	})
	if err != nil {
		return err
	}
	return respondDocument(r, docID, false)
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
	if err := authorizeCollectionRecord(r, tx, dest, "updateDocument"); err != nil {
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
		if err := authorizeCollectionRecord(r, tx, src, "updateDocument"); err != nil {
			return err
		}
		if _, _, err := removeFromStructure(r, tx, src, d.Id); err != nil {
			return err
		}
	}
	return restoreTo(r, tx, d.Record, dest.Id)
}

// authorizeCollectionRecord authorizes an action on a loaded collection.
func authorizeCollectionRecord(r *service.Request, tx core.App, rec *core.Record, action string) error {
	c, err := policy.LoadCollection(tx, r.Actor, rec)
	if err != nil {
		return err
	}
	if !policy.CanCollection(r.Actor, action, c) {
		return api.AuthorizationError()
	}
	return nil
}

// restoreTo is Document.restoreTo: the document, and the children archived
// with it, return to the collection. A parent that is no longer an active
// published document of the collection is dropped.
func restoreTo(r *service.Request, tx core.App, d *core.Record, collectionID string) error {
	c, err := records.FindByPk(tx, "collections", collectionID, false)
	if err != nil {
		return err
	}
	if parentID := d.GetString("parentDocumentId"); parentID != "" {
		parent, err := Find(tx, parentID, false)
		if err != nil {
			return err
		}
		if parent == nil || parent.GetString("publishedAt") == "" || parent.GetString("archivedAt") != "" ||
			parent.GetString("outlineCollectionId") != collectionID {
			d.Set("parentDocumentId", "")
		}
	}
	if d.GetString("publishedAt") != "" && c != nil && c.GetString("archivedAt") == "" && !containsNode(structureOf(c), d.Id) {
		node, err := navigationNode(tx, d, true)
		if err != nil {
			return err
		}
		if err := saveStructure(r.Ctx, tx, c, insertNode(structureOf(c), d.GetString("parentDocumentId"), node, nil)); err != nil {
			return err
		}
	}

	if d.GetString("deletedAt") != "" {
		d.Set("deletedAt", "")
		d.Set("deprecatedReason", "")
		d.Set("outlineCollectionId", collectionID)
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "restore"}), d); err != nil {
			return err
		}
	}
	if d.GetString("archivedAt") == "" {
		return nil
	}
	var restoreChildren func(parentID string) error
	restoreChildren = func(parentID string) error {
		children, err := publishedChildren(tx, parentID)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := restoreChildren(child.Id); err != nil {
				return err
			}
			child.Set("archivedAt", "")
			child.Set("deprecatedReason", "")
			child.Set("outlineCollectionId", collectionID)
			touch(r, child)
			if err := tx.SaveWithContext(reqctx.WithoutEvent(r.Ctx), child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := restoreChildren(d.Id); err != nil {
		return err
	}
	d.Set("archivedAt", "")
	d.Set("deprecatedReason", "")
	d.Set("outlineCollectionId", collectionID)
	touch(r, d)
	return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "unarchive"}), d)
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
		if v < 0 || v != float64(int(v)) {
			return api.ValidationError("index: Too small: expected number to be >=0")
		}
		i := int(v)
		index = &i
	}
	var (
		moved   []*core.Record
		changed bool
	)
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := loadIn(r, tx, id, "move", false)
		if err != nil {
			return err
		}
		switch {
		case parentID != "":
			parent, err := loadIn(r, tx, parentID, "update", false)
			if err != nil {
				return err
			}
			parentID = parent.Id
			collectionID = parent.GetString("outlineCollectionId")
			if parent.GetString("publishedAt") == "" {
				return api.InvalidRequestError("Cannot move document inside a draft")
			}
		case collectionID != "":
			c, err := records.FindByPk(tx, "collections", collectionID, false)
			if err != nil {
				return err
			}
			if c == nil {
				return api.AuthorizationError()
			}
			if err := authorizeCollectionRecord(r, tx, c, "updateDocument"); err != nil {
				return err
			}
		default:
			return api.InvalidRequestError("collectionId is required to move a document")
		}
		changed = collectionID != d.GetString("outlineCollectionId")
		moved, err = move(r, tx, d.Record, collectionID, parentID, index)
		return err
	})
	if err != nil {
		return err
	}

	recs := make([]*core.Record, len(moved))
	for i, d := range moved {
		if recs[i], err = Find(r.E.App, d.Id, false); err != nil {
			return err
		}
	}
	recs = slices.DeleteFunc(recs, func(rec *core.Record) bool { return rec == nil })
	docs, err := policy.LoadDocuments(r.E.App, r.Actor, recs, false)
	if err != nil {
		return err
	}
	data, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	policies := []any{}
	if changed {
		for _, p := range policy.DocumentPolicies(r.Actor, docs) {
			policies = append(policies, p)
		}
	}
	return api.OK(r.E, map[string]any{
		// collections is kept for backwards compatibility.
		"data":     map[string]any{"documents": data, "collections": []any{}},
		"policies": policies,
	})
}

// move is documentMover: the document, with its subtree, moves to the
// collection under parentID at index. It returns the moved documents: the
// descendants when the collection changed, then the document.
func move(r *service.Request, tx core.App, d *core.Record, collectionID, parentID string, index *int) ([]*core.Record, error) {
	previousCollectionID := d.GetString("outlineCollectionId")
	collectionChanged := collectionID != previousCollectionID
	var collectionIDs []string

	current, err := records.FindByPk(tx, "collections", previousCollectionID, true)
	if err != nil {
		return nil, err
	}
	next := current
	if collectionChanged {
		next = nil
		if collectionID != "" {
			if next, err = records.FindByPk(tx, "collections", collectionID, false); err != nil {
				return nil, err
			}
		}
	}

	if d.GetString("publishedAt") != "" {
		var removed *Node
		fromIndex := 0
		if current != nil {
			var nodes []Node
			nodes, removed, fromIndex = removeNode(structureOf(current), d.Id)
			current.Set("documentStructure", nodes)
			if collectionChanged {
				if err := saveStructure(r.Ctx, tx, current, nodes); err != nil {
					return nil, err
				}
			}
		}
		node := Node{}
		if removed != nil {
			node = *removed
		} else if node, err = navigationNode(tx, d, false); err != nil {
			return nil, err
		}
		// Reordering within the same parent shifts the later siblings once
		// the document is removed.
		toIndex := index
		if index != nil && d.GetString("parentDocumentId") == parentID && !collectionChanged && fromIndex < *index {
			i := *index - 1
			toIndex = &i
		}
		d.Set("outlineCollectionId", collectionID)
		d.Set("parentDocumentId", parentID)
		touch(r, d)
		if next != nil {
			nodes := structureOf(next)
			if !containsNode(nodes, d.Id) {
				nodes = insertNode(nodes, parentID, node, toIndex)
			}
			if err := saveStructure(r.Ctx, tx, next, nodes); err != nil {
				return nil, err
			}
		}
		if current != nil {
			collectionIDs = append(collectionIDs, current.Id)
		}
	} else {
		d.Set("outlineCollectionId", collectionID)
		d.Set("parentDocumentId", parentID)
		touch(r, d)
		// A personal collection has no drafts, so a draft moved into it is
		// published.
		if next != nil && next.GetString("ownerId") != "" {
			if index == nil {
				siblings := structureOf(next)
				if parentID != "" {
					_, parent, _ := removeNode(siblings, parentID)
					siblings = nil
					if parent != nil {
						siblings = parent.Children
					}
				}
				n := len(siblings)
				index = &n
			}
			if err := publish(r, tx, d, collectionID, index); err != nil {
				return nil, err
			}
			if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "publish"}), d); err != nil {
				return nil, err
			}
		}
	}

	var moved []*core.Record
	if collectionChanged {
		children, err := childDocumentIDs(tx, d.Id, "", false)
		if err != nil {
			return nil, err
		}
		if len(children) > 0 {
			params := dbx.Params{"outlineCollectionId": collectionID}
			if collectionID == "" {
				// Moved to drafts: the children move up to the parent.
				d.Set("publishedAt", "")
				params = dbx.Params{"parentDocumentId": d.GetString("parentDocumentId")}
			}
			if _, err := tx.DB().Update(documentsName, params, dbx.In("id", list.ToInterfaceSlice(children)...)).Execute(); err != nil {
				return nil, err
			}
			if err := tx.RecordQuery(documentsName).AndWhere(dbx.In("id", list.ToInterfaceSlice(children)...)).All(&moved); err != nil {
				return nil, err
			}
		} else if collectionID == "" {
			d.Set("publishedAt", "")
		}
		if next != nil {
			collectionIDs = append(collectionIDs, next.Id)
		}

		// Pins of the moved documents to the previous collection go, and
		// all of their pins when they move to a personal collection, which
		// shows no pins.
		var where dbx.Expression = dbx.HashExp{"outlineCollectionId": previousCollectionID}
		if next != nil && next.GetString("ownerId") != "" {
			where = nil
		}
		if err := deletePins(r, tx, append([]string{d.Id}, children...), where); err != nil {
			return nil, err
		}
	}
	moved = append(moved, d)

	documentIDs := make([]string, len(moved))
	for i, m := range moved {
		documentIDs[i] = m.Id
	}
	event := reqctx.EventOptions{Name: "move", Data: map[string]any{"collectionIds": collectionIDs, "documentIds": documentIDs}}
	return moved, tx.SaveWithContext(r.Audited(event), d)
}

// publish is Document.publish for a draft: it joins the collection's
// structure at index, under its parent when the parent is in the same
// collection, and copies the parent's memberships. The caller saves it.
func publish(r *service.Request, tx core.App, d *core.Record, collectionID string, index *int) error {
	if d.GetString("outlineCollectionId") == "" {
		d.Set("outlineCollectionId", collectionID)
	}
	collectionID = d.GetString("outlineCollectionId")
	if parentID := d.GetString("parentDocumentId"); parentID != "" && collectionID != "" {
		var parentCollection string
		err := tx.DB().Select("outlineCollectionId").From(documentsName).
			Where(dbx.HashExp{"id": parentID}).Limit(1).Row(&parentCollection)
		if err != nil || parentCollection != collectionID {
			d.Set("parentDocumentId", "")
		}
	}
	if collectionID != "" {
		c, err := records.FindByPk(tx, "collections", collectionID, false)
		if err != nil {
			return err
		}
		if c != nil {
			nodes := structureOf(c)
			if !containsNode(nodes, d.Id) {
				node, err := navigationNode(tx, d, false)
				if err != nil {
					return err
				}
				if index == nil {
					first := 0
					index = &first
				}
				if err := saveStructure(r.Ctx, tx, c, insertNode(nodes, d.GetString("parentDocumentId"), node, index)); err != nil {
					return err
				}
			}
		}
	}
	if parentID := d.GetString("parentDocumentId"); parentID != "" {
		if err := copyMemberships(tx, parentID, d.Id); err != nil {
			return err
		}
	}
	d.Set("publishedAt", now())
	return nil
}

// copyMemberships is UserMembership.copy and GroupMembership.copy: the
// document gets the parent's memberships, sourced from the parent's (or
// their source), without events.
func copyMemberships(tx core.App, fromID, toID string) error {
	for _, table := range []string{"user_permissions", "group_permissions"} {
		key := "userId"
		if table == "group_permissions" {
			key = "groupId"
		}
		var ms []*core.Record
		if err := tx.RecordQuery(table).AndWhere(dbx.HashExp{"documentId": fromID}).All(&ms); err != nil {
			return err
		}
		c, err := tx.FindCachedCollectionByNameOrId(table)
		if err != nil {
			return err
		}
		for _, m := range ms {
			source := m.GetString("sourceId")
			if source == "" {
				source = m.Id
			}
			copied := records.New(c)
			copied.Load(map[string]any{
				"documentId":  toID,
				key:           m.GetString(key),
				"sourceId":    source,
				"permission":  m.GetString("permission"),
				"createdById": m.GetString("createdById"),
			})
			if err := tx.SaveNoValidate(copied); err != nil {
				return err
			}
		}
	}
	return nil
}
