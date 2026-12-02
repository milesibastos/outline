package auth

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// RegisterAccountCleanup deletes a person's account once its last user is
// deleted, soft (users.delete) or hard (a destroyed workspace). An account
// holds the email, name and avatar that Outline keeps only on the user it
// anonymizes or destroys, so the account goes with its last user. Deleting
// it also removes its linked identities and revokes its sessions.
//
// The hooks run in the transaction that deletes the user, so no deletion
// path can leave an orphan account behind.
func RegisterAccountCleanup(app core.App) {
	app.OnRecordUpdate("users").BindFunc(func(e *core.RecordEvent) error {
		wasLive := e.Record.Original().GetString("deletedAt") == ""
		if err := e.Next(); err != nil {
			return err
		}
		if !wasLive || e.Record.GetString("deletedAt") == "" {
			return nil
		}
		return deleteOrphanAccount(e, e.Record.GetString("accountId"))
	})
	app.OnRecordDelete("users").BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return deleteOrphanAccount(e, e.Record.GetString("accountId"))
	})
}

// deleteOrphanAccount deletes the account with id unless a user that is not
// deleted still uses it.
func deleteOrphanAccount(e *core.RecordEvent, id string) error {
	if id == "" {
		return nil
	}
	var orphans []*core.Record
	err := e.App.RecordQuery(AccountsCollection).
		AndWhere(dbx.HashExp{"id": id}).
		AndWhere(dbx.NewExp("NOT EXISTS (SELECT 1 FROM {{users}} u WHERE u.[[accountId]] = {:id} AND u.[[deletedAt]] = '')", dbx.Params{"id": id})).
		All(&orphans)
	if err != nil || len(orphans) == 0 {
		return err
	}
	return e.App.DeleteWithContext(e.Context, orphans[0])
}
