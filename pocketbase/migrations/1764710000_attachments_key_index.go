package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

// Files are looked up by their storage key on every upload and unsigned
// download (files.create, files.get), so index attachments.key.
func init() {
	m.Register(func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("attachments")
		if err != nil {
			return err
		}
		c.AddIndex("attachments_key", false, "`key`", "")
		return app.Save(c)
	}, func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("attachments")
		if err != nil {
			return err
		}
		c.RemoveIndex("attachments_key")
		return app.Save(c)
	})
}
