package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

// A document's revisions are always read newest first (Revision.findLatest,
// findAt, before and revisions.list), so index them by document and date.
// The index replaces the one on documentId alone.
func init() {
	m.Register(func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("revisions")
		if err != nil {
			return err
		}
		c.RemoveIndex("revisions_document_id")
		c.AddIndex("revisions_document_id_created_at", false, "`documentId`, `createdAt`", "")
		return app.Save(c)
	}, func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("revisions")
		if err != nil {
			return err
		}
		c.RemoveIndex("revisions_document_id_created_at")
		c.AddIndex("revisions_document_id", false, "`documentId`", "")
		return app.Save(c)
	})
}
