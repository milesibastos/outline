package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

// Deleting an account makes PocketBase look up the users that still point
// at it by accountId alone, which the partial unique index on accountId and
// teamId cannot serve, so index users.accountId.
func init() {
	m.Register(func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		c.AddIndex("users_account_id", false, "`accountId`", "")
		return app.Save(c)
	}, func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		c.RemoveIndex("users_account_id")
		return app.Save(c)
	})
}
