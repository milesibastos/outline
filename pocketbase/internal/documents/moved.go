package documents

import (
	"cmp"
	"context"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/events"
)

// DocumentMoved is DocumentMovedProcessor: once a document changes place,
// through a move, a restore or an unarchive, the sourced memberships of it
// and its descendants are rebuilt. The memberships of its new parent (their
// sources) reach it and its published descendants, unless it is a draft,
// and the memberships granted on it or its descendants reach their own
// published descendants again. Copies of anything else go.
//
// Unlike Outline, a move that changed neither the document's parent nor
// whether it is published, such as a reorder among its siblings, rebuilds
// nothing: the copies depend only on those.
func DocumentMoved(ctx context.Context, app core.App, ev events.Event) error {
	if !changesPlace(nil, ev) {
		return nil
	}
	return app.RunInTransaction(func(tx core.App) error {
		d, err := Find(tx, ev.DocumentID, false)
		if err != nil || d == nil || d.GetBool("template") {
			return err
		}
		children, err := childDocumentIDs(tx, d.Id, "")
		if err != nil {
			return err
		}
		ids := list.ToInterfaceSlice(append([]string{d.Id}, children...))

		// The subtree is loaded once, so that the published descendants of
		// each membership's document are found without a query each.
		var subtree []struct {
			ID          string `db:"id"`
			ParentID    string `db:"parentDocumentId"`
			PublishedAt string `db:"publishedAt"`
		}
		if err := tx.DB().Select("id", "parentDocumentId", "publishedAt").From(documentsName).
			Where(dbx.In("id", ids...)).All(&subtree); err != nil {
			return err
		}
		publishedChildren := map[string][]string{}
		for _, doc := range subtree {
			if doc.PublishedAt != "" {
				publishedChildren[doc.ParentID] = append(publishedChildren[doc.ParentID], doc.ID)
			}
		}

		// publishedDescendants are the published descendants of a document
		// that are not under a draft.
		publishedDescendants := func(id string) []string {
			var out []string
			for parents := []string{id}; len(parents) > 0; {
				var next []string
				for _, p := range parents {
					next = append(next, publishedChildren[p]...)
				}
				out = append(out, next...)
				parents = next
			}
			return out
		}
		inherited := append([]string{d.Id}, publishedDescendants(d.Id)...)

		// A draft is not shared through its parent: it gets the parent's
		// memberships once it is published (copyMemberships), as a draft
		// created under the parent does, and a membership grants read on a
		// draft.
		var parentID string
		if d.GetString("publishedAt") != "" {
			parentID = d.GetString("parentDocumentId")
		}

		for _, kind := range membershipKinds {
			var roots []*core.Record
			if parentID != "" {
				if roots, err = rootMemberships(tx, kind, parentID); err != nil {
					return err
				}
			}
			var own []*core.Record
			if err := kind.live(tx).AndWhere(dbx.HashExp{"sourceId": ""}).AndWhere(dbx.In("documentId", ids...)).All(&own); err != nil {
				return err
			}

			// Every copy in the subtree goes, the copies of its own
			// memberships too, as they are recreated below.
			copies := dbx.And(dbx.Not(dbx.HashExp{"sourceId": ""}), dbx.In("documentId", ids...))
			if kind.paranoid {
				_, err = tx.DB().Update(kind.table, dbx.Params{"deletedAt": now()}, dbx.And(copies, dbx.HashExp{"deletedAt": ""})).Execute()
			} else {
				_, err = tx.DB().Delete(kind.table, copies).Execute()
			}
			if err != nil {
				return err
			}

			for _, m := range roots {
				if err := saveSourcedCopies(ctx, tx, m, kind.key, inherited); err != nil {
					return err
				}
			}
			for _, m := range own {
				if err := saveSourcedCopies(ctx, tx, m, kind.key, publishedDescendants(m.GetString("documentId"))); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// changesPlace is false for a documents.move whose changeset changes none
// of the fields the sourced memberships depend on, which needs no job.
func changesPlace(_ core.App, ev events.Event) bool {
	return ev.Name != "documents.move" || ev.Changes.Has("parentDocumentId") || ev.Changes.Has("publishedAt")
}

// rootMemberships is findRootMembershipsForDocument: the live memberships
// on the document, each replaced by its source when it is a copy. Deleted
// group memberships are left out, as GroupMembership is paranoid, and so
// is a root that is not a document's own membership.
func rootMemberships(app core.App, kind membershipKind, documentID string) ([]*core.Record, error) {
	var ms []*core.Record
	if err := kind.live(app).AndWhere(dbx.HashExp{"documentId": documentID}).All(&ms); err != nil {
		return nil, err
	}
	if len(ms) == 0 {
		return nil, nil
	}
	rootIDs := make([]any, len(ms))
	for i, m := range ms {
		rootIDs[i] = cmp.Or(m.GetString("sourceId"), m.Id)
	}
	var roots []*core.Record
	if err := kind.live(app).AndWhere(dbx.In("id", rootIDs...)).All(&roots); err != nil {
		return nil, err
	}

	// Only a document's own membership is copied: createSourcedMemberships
	// skips a copy and a membership without a document.
	return slices.DeleteFunc(roots, func(m *core.Record) bool { return !isSource(m) }), nil
}
