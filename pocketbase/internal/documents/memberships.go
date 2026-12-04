package documents

import (
	"context"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/records"
)

// membershipKind is a membership table and its member column. Group
// memberships are paranoid: a deleted one keeps a deletedAt and grants
// nothing.
type membershipKind struct {
	table, key string
	paranoid   bool
}

// membershipKinds are the document membership tables.
var membershipKinds = []membershipKind{{"user_permissions", "userId", false}, {"group_permissions", "groupId", true}}

// live queries the kind's memberships that are not deleted.
func (k membershipKind) live(app core.App) *dbx.SelectQuery {
	q := app.RecordQuery(k.table)
	if k.paranoid {
		q.AndWhere(dbx.HashExp{"deletedAt": ""})
	}
	return q
}

// bindMembershipHooks binds the hooks of UserMembership and GroupMembership
// that keep sourced memberships in step: a document membership is copied
// to the document's published descendants (createSourcedMemberships), a
// change of its permission reaches the copies (updateSourcedMemberships),
// and soft-deleting a group membership soft-deletes its copies
// (GroupMembership.destroySourcedMemberships). Copies of a membership
// deleted for good go with it by the sourceId relation.
func bindMembershipHooks(app core.App) {
	for _, kind := range membershipKinds {
		app.OnRecordCreate(kind.table).BindFunc(func(e *core.RecordEvent) error {
			if err := e.Next(); err != nil || !isSource(e.Record) {
				return err
			}
			ids, err := childDocumentIDs(e.App, e.Record.GetString("documentId"), "documents.publishedAt != ''")
			if err != nil {
				return err
			}
			return saveSourcedCopies(e.App.Context(), e.App, e.Record, kind.key, ids)
		})
		app.OnRecordUpdate(kind.table).BindFunc(func(e *core.RecordEvent) error {
			m, orig := e.Record, e.Record.Original()
			changed := m.GetString("permission") != orig.GetString("permission")
			deleted := kind.paranoid && m.GetString("deletedAt") != "" && orig.GetString("deletedAt") == ""
			if err := e.Next(); err != nil || !isSource(m) {
				return err
			}
			copies := dbx.HashExp{kind.key: m.GetString(kind.key), "sourceId": m.Id}
			if changed {
				if _, err := e.App.DB().Update(kind.table, dbx.Params{"permission": m.GetString("permission")}, copies).Execute(); err != nil {
					return err
				}
			}
			if deleted {
				live := dbx.And(copies, dbx.HashExp{"deletedAt": ""})
				if _, err := e.App.DB().Update(kind.table, dbx.Params{"deletedAt": m.GetString("deletedAt")}, live).Execute(); err != nil {
					return err
				}
			}
			return nil
		})
	}
}

// isSource reports whether the membership is a document's own, which its
// descendants copy.
func isSource(m *core.Record) bool {
	return m.GetString("documentId") != "" && m.GetString("sourceId") == ""
}

// saveSourcedCopies is createSourcedMemberships: the source membership m
// is copied to the documents.
func saveSourcedCopies(ctx context.Context, app core.App, m *core.Record, key string, documentIDs []string) error {
	for _, id := range documentIDs {
		if err := saveSourcedCopy(ctx, app, m, key, id, m.Id); err != nil {
			return err
		}
	}
	return nil
}

// CopyMemberships is UserMembership.copy and GroupMembership.copy: the
// document gets the parent's live memberships, sourced from the parent's
// (or their source). Deleted group memberships are left out, as
// GroupMembership.findAll is paranoid.
func CopyMemberships(ctx context.Context, tx core.App, fromID, toID string) error {
	for _, kind := range membershipKinds {
		var ms []*core.Record
		if err := kind.live(tx).AndWhere(dbx.HashExp{"documentId": fromID}).All(&ms); err != nil {
			return err
		}
		for _, m := range ms {
			source := m.GetString("sourceId")
			if source == "" {
				source = m.Id
			}
			if err := saveSourcedCopy(ctx, tx, m, kind.key, toID, source); err != nil {
				return err
			}
		}
	}
	return nil
}

// saveSourcedCopy saves a copy of the membership m on the document,
// sourced from sourceID, without validation or events.
func saveSourcedCopy(ctx context.Context, app core.App, m *core.Record, key, documentID, sourceID string) error {
	copied := records.New(m.Collection())
	copied.Load(map[string]any{
		"documentId":  documentID,
		key:           m.GetString(key),
		"sourceId":    sourceID,
		"permission":  m.GetString("permission"),
		"createdById": m.GetString("createdById"),
	})
	return app.WithContext(reqctx.WithoutEvent(ctx)).SaveNoValidate(copied)
}
