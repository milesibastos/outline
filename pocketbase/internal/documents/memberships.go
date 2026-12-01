package documents

import (
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// membershipKeys are the member columns of the membership tables.
var membershipKeys = map[string]string{"user_permissions": "userId", "group_permissions": "groupId"}

// bindMembershipHooks binds the hooks of UserMembership and GroupMembership
// that keep sourced memberships in step: a document membership is copied
// to the document's published descendants (createSourcedMemberships), and
// a change of its permission reaches the copies (updateSourcedMemberships).
// Copies are deleted with their source by the sourceId relation.
func bindMembershipHooks(app core.App) {
	tables := []string{"user_permissions", "group_permissions"}
	app.OnRecordCreate(tables...).BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if !isSource(e.Record) {
			return nil
		}
		return recreateSourcedMemberships(e, e.Record)
	})
	app.OnRecordUpdate(tables...).BindFunc(func(e *core.RecordEvent) error {
		m := e.Record
		changed := m.GetString("permission") != m.Original().GetString("permission")
		if err := e.Next(); err != nil {
			return err
		}
		if !changed || !isSource(m) {
			return nil
		}
		table := m.Collection().Name
		_, err := e.App.DB().Update(table, dbx.Params{"permission": m.GetString("permission")}, dbx.HashExp{
			membershipKeys[table]: m.GetString(membershipKeys[table]),
			"sourceId":            m.Id,
		}).Execute()
		return err
	})
}

// isSource reports whether the membership is a document's own, which its
// descendants copy.
func isSource(m *core.Record) bool {
	return m.GetString("documentId") != "" && m.GetString("sourceId") == ""
}

// recreateSourcedMemberships is recreateSourcedMemberships: the copies of
// the membership on the document's published descendants are made again,
// without hooks or events.
func recreateSourcedMemberships(e *core.RecordEvent, m *core.Record) error {
	ids, err := childDocumentIDs(e.App, m.GetString("documentId"), "documents.publishedAt != ''")
	if err != nil || len(ids) == 0 {
		return err
	}
	table := m.Collection().Name
	key := membershipKeys[table]
	_, err = e.App.DB().Delete(table, dbx.And(
		dbx.HashExp{key: m.GetString(key), "sourceId": m.Id},
		dbx.In("documentId", list.ToInterfaceSlice(ids)...),
	)).Execute()
	if err != nil {
		return err
	}
	ctx := reqctx.WithoutEvent(e.Context)
	for _, id := range ids {
		copied := records.New(m.Collection())
		copied.Load(map[string]any{
			"documentId":  id,
			key:           m.GetString(key),
			"permission":  m.GetString("permission"),
			"sourceId":    m.Id,
			"createdById": m.GetString("createdById"),
		})
		if err := e.App.SaveNoValidateWithContext(ctx, copied); err != nil {
			return err
		}
	}
	return nil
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
			c, err := tx.FindCachedCollectionByNameOrId("user_permissions")
			if err != nil {
				return err
			}
			m = records.New(c)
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
