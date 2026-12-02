package documents

import (
	"database/sql"
	"errors"
	"math"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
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
		d, err := load(r, tx, id, action, withDeleted)
		if err != nil {
			return err
		}
		docID = d.Id
		return write(tx, d)
	})
	if err != nil {
		return err
	}
	d, err := load(r, r.E.App, docID, "read", false)
	if err != nil {
		return err
	}
	data, err := r.Present.Document(r.Ctx, d, present.DocumentOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": data, "policies": policy.DocumentPolicies(r.Actor, []*policy.Document{d})})
}

// readReason reads the optional deprecation reason.
func readReason(b api.Body) (reason string, set bool, err error) {
	if !b.Has("reason") {
		return "", false, nil
	}
	reason, err = collections.ReadReason(b, "reason")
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
		d, err := load(r, tx, id, "delete", false)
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
// (see onDestroy and updateStructure).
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
			params := dbx.Params{"deletedAt": deletedAt, "deletedById": r.Actor.ID()}
			if err := collections.UpdateDocuments(r, tx, dbx.In("id", list.ToInterfaceSlice(ids)...), params); err != nil {
				return err
			}
		}
	}
	d.Set("deletedAt", deletedAt)
	touch(r, d.Record)
	event := reqctx.EventOptions{Name: "delete", Data: map[string]any{"title": d.GetString("title")}}
	return tx.SaveWithContext(r.Audited(event), d.Record)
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
	return writeDocument(r, id, "read", true, func(tx core.App, d *policy.Document) error {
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
		if nodes, removed, _ := removeNode(structureOf(src), d.Id); removed != nil {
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
		nodes := structureOf(c)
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
		// ParanoidModel's BeforeRestore hook clears the deleting user.
		d.Set("deletedAt", "")
		d.Set("deletedById", "")
		d.Set("deprecatedReason", "")
		d.Set("outlineCollectionId", c.Id)
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "restore"}), d); err != nil {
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
		d, err := load(r, tx, id, "move", false)
		if err != nil {
			return err
		}
		var target *core.Record
		switch {
		case parentID != "":
			parent, err := load(r, tx, parentID, "update", false)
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
// collection c under parentID at index (appended when nil). It returns the
// ids of the moved documents (the descendants when the collection changed,
// then the document) and whether the collection changed.
func move(r *service.Request, tx core.App, d, c *core.Record, parentID string, index *int) ([]string, bool, error) {
	previousID, previousParent := d.GetString("outlineCollectionId"), d.GetString("parentDocumentId")
	changed := c.Id != previousID
	collectionIDs := []string{}

	var current *core.Record
	if previousID != "" {
		var err error
		if current, err = records.FindByPk(tx, "collections", previousID, true); err != nil {
			return nil, false, err
		}
	}
	d.Set("outlineCollectionId", c.Id)
	d.Set("parentDocumentId", parentID)
	touch(r, d)

	if d.GetString("publishedAt") != "" {
		var (
			nodes   = structureOf(c)
			removed *Node
			from    int
		)
		if current != nil {
			var currentNodes []Node
			currentNodes, removed, from = removeNode(structureOf(current), d.Id)
			if !changed {
				nodes = currentNodes
			} else if err := saveStructure(r.Ctx, tx, current, currentNodes); err != nil {
				return nil, false, err
			}
		}
		node := Node{}
		if removed != nil {
			node = *removed
		} else {
			var err error
			if node, err = navigationNode(tx, d, false); err != nil {
				return nil, false, err
			}
		}

		// Reordering within the same parent shifts the later siblings once
		// the document is removed.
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
	} else if c.GetString("ownerId") != "" {
		// A personal collection has no drafts, so a draft moved into it is
		// published.
		if err := publish(r, tx, d, c, index); err != nil {
			return nil, false, err
		}
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "publish"}), d); err != nil {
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
		if moved, err = updateDescendants(r, tx, d, "", dbx.Params{"outlineCollectionId": c.Id}); err != nil {
			return nil, false, err
		}
		collectionIDs = append(collectionIDs, c.Id)

		// Pins of the moved documents to the previous collection go, and
		// all of their pins when they move to a personal collection, which
		// shows no pins.
		var pins dbx.Expression = dbx.In("documentId", list.ToInterfaceSlice(append([]string{d.Id}, moved...))...)
		if c.GetString("ownerId") == "" {
			pins = dbx.And(pins, dbx.HashExp{"outlineCollectionId": previousID})
		}
		if err := collections.DeletePins(r, tx, pins); err != nil {
			return nil, false, err
		}
	}
	moved = append(moved, d.Id)
	event := reqctx.EventOptions{Name: "move", Data: map[string]any{"collectionIds": collectionIDs, "documentIds": moved}}
	return moved, changed, tx.SaveWithContext(r.Audited(event), d)
}

// publish is Document.publish for a draft: it joins the structure of the
// collection c at index (appended when nil), under its parent when the
// parent is in c, and gets the parent's memberships. The caller saves it.
func publish(r *service.Request, tx core.App, d, c *core.Record, index *int) error {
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
			return err
		}
		if parentCollection != c.Id {
			parentID = ""
			d.Set("parentDocumentId", "")
		}
	}
	nodes := structureOf(c)
	if findNode(nodes, d.Id) == nil {
		node, err := navigationNode(tx, d, false)
		if err != nil {
			return err
		}
		if err := saveStructure(r.Ctx, tx, c, insertNode(nodes, parentID, node, index)); err != nil {
			return err
		}
	}
	if parentID != "" {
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
	for _, kind := range []struct{ table, key string }{{"user_permissions", "userId"}, {"group_permissions", "groupId"}} {
		var ms []*core.Record
		if err := tx.RecordQuery(kind.table).AndWhere(dbx.HashExp{"documentId": fromID}).All(&ms); err != nil {
			return err
		}
		c, err := tx.FindCachedCollectionByNameOrId(kind.table)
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
				kind.key:      m.GetString(kind.key),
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
