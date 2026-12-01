package documents

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// membershipKinds are the membership tables and their member columns.
var membershipKinds = []struct{ table, key string }{{"user_permissions", "userId"}, {"group_permissions", "groupId"}}

// bindMembershipHooks binds the hooks of UserMembership and GroupMembership
// that keep sourced memberships in step: a document membership is copied
// to the document's published descendants (createSourcedMemberships), and
// a change of its permission reaches the copies (updateSourcedMemberships).
// Copies are deleted with their source by the sourceId relation.
func bindMembershipHooks(app core.App) {
	for _, kind := range membershipKinds {
		app.OnRecordCreate(kind.table).BindFunc(func(e *core.RecordEvent) error {
			if err := e.Next(); err != nil || !isSource(e.Record) {
				return err
			}
			return createSourcedMemberships(e, kind.key)
		})
		app.OnRecordUpdate(kind.table).BindFunc(func(e *core.RecordEvent) error {
			m := e.Record
			changed := m.GetString("permission") != m.Original().GetString("permission")
			if err := e.Next(); err != nil || !changed || !isSource(m) {
				return err
			}
			_, err := e.App.DB().Update(kind.table, dbx.Params{"permission": m.GetString("permission")},
				dbx.HashExp{kind.key: m.GetString(kind.key), "sourceId": m.Id}).Execute()
			return err
		})
	}
}

// isSource reports whether the membership is a document's own, which its
// descendants copy.
func isSource(m *core.Record) bool {
	return m.GetString("documentId") != "" && m.GetString("sourceId") == ""
}

// createSourcedMemberships copies a new document membership to the
// document's published descendants.
func createSourcedMemberships(e *core.RecordEvent, key string) error {
	ids, err := childDocumentIDs(e.App, e.Record.GetString("documentId"), "documents.publishedAt != ''")
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := saveSourcedCopy(e.Context, e.App, e.Record, key, id, e.Record.Id); err != nil {
			return err
		}
	}
	return nil
}

// copyMemberships is UserMembership.copy and GroupMembership.copy: the
// document gets the parent's memberships, sourced from the parent's (or
// their source).
func copyMemberships(ctx context.Context, tx core.App, fromID, toID string) error {
	for _, kind := range membershipKinds {
		var ms []*core.Record
		if err := tx.RecordQuery(kind.table).AndWhere(dbx.HashExp{"documentId": fromID}).All(&ms); err != nil {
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
	return app.SaveNoValidateWithContext(reqctx.WithoutEvent(ctx), copied)
}

// grantOwnerAccess is Document.grantOwnerAccess: owners get the manage
// permission on the document, recorded as documents.add_user.
func grantOwnerAccess(r *service.Request, tx core.App, d *core.Record, userIDs []string) error {
	for _, userID := range userIDs {
		m := &core.Record{}
		err := tx.RecordQuery("user_permissions").
			AndWhere(dbx.HashExp{"documentId": d.Id, "userId": userID}).Limit(1).One(m)
		isNew := errors.Is(err, sql.ErrNoRows)
		switch {
		case err != nil && !isNew:
			return err
		case isNew:
			if m, err = records.NewIn(tx, "user_permissions"); err != nil {
				return err
			}
			m.Load(map[string]any{"documentId": d.Id, "userId": userID, "createdById": r.Actor.ID()})
		case m.GetString("permission") == policy.PermissionAdmin && m.GetString("sourceId") == "":
			continue
		}
		m.Set("permission", policy.PermissionAdmin)
		m.Set("sourceId", "")
		event := reqctx.EventOptions{Namespace: documentsName, Name: "add_user", Data: map[string]any{"isNew": isNew}}
		if err := tx.SaveWithContext(r.Audited(event), m); err != nil {
			return err
		}
	}
	return nil
}
