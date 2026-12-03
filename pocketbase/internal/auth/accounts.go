package auth

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// RegisterAccountCleanup deletes a person's account once its last user is
// deleted, soft (users.delete) or hard (a destroyed workspace), or unlinked
// from it. An account holds the email, name and avatar that Outline keeps
// only on the user it anonymizes or destroys, so the account goes with its
// last user. Deleting it also removes its linked identities and revokes its
// sessions.
//
// The hooks write the user and delete the account in one transaction, the
// caller's when it has one, so no deletion path can leave an orphan account
// behind.
func RegisterAccountCleanup(app core.App) {
	app.OnRecordUpdate("users").BindFunc(func(e *core.RecordEvent) error {
		// The user as it was loaded. A record built in memory has a blank
		// original, so it counts as live and unlinked.
		orig := e.Record.Original()
		wasLive := orig.GetString("deletedAt") == ""
		previous := orig.GetString("accountId")
		return inTransaction(e, func() error {
			if err := e.Next(); err != nil {
				return err
			}
			current := e.Record.GetString("accountId")

			// The user left the account it was linked to, which may have no
			// other user now.
			if previous != current {
				if err := deleteOrphanAccount(e, previous); err != nil {
					return err
				}
			}
			if !wasLive || e.Record.GetString("deletedAt") == "" {
				return nil
			}
			return deleteOrphanAccount(e, current)
		})
	})
	app.OnRecordDelete("users").BindFunc(func(e *core.RecordEvent) error {
		return inTransaction(e, func() error {
			if err := e.Next(); err != nil {
				return err
			}
			return deleteOrphanAccount(e, e.Record.GetString("accountId"))
		})
	})
}

// inTransaction runs fn with e.App in a transaction, the caller's when it
// has one, and restores e.App afterwards.
func inTransaction(e *core.RecordEvent, fn func() error) error {
	original := e.App
	defer func() { e.App = original }()
	return e.App.RunInTransaction(func(tx core.App) error {
		e.App = tx
		return fn()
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
