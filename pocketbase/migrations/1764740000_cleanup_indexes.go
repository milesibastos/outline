package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

// index is a non-unique index a migration adds to an existing collection.
type index struct{ collection, name, columns, where string }

// Indexes for the cleanup cron tasks: CleanupDeletedDocumentsTask looks for
// documents in the trash by deletedAt every hour, and
// CleanupDocumentInsightsTask and CleanupOAuthAuthorizationCodeTask prune by
// date and expiry, which no index covered.
func init() {
	m.Register(indexMigration([]index{
		{"documents", "documents_deleted_at", "`deletedAt`", "`deletedAt` != ''"},
		{"document_insights", "document_insights_date", "`date`", ""},
		{"oauth_authorization_codes", "oauth_authorization_codes_expires_at", "`expiresAt`", ""},
	}))
}

// indexMigration is a migration that adds the indexes, and removes them when
// reverted. Each migration file registers its own, since PocketBase names a
// migration after the file that calls m.Register.
func indexMigration(indexes []index) (up, down func(core.App) error) {
	return func(app core.App) error {
			return eachIndex(app, indexes, func(c *core.Collection, i index) {
				c.AddIndex(i.name, false, i.columns, i.where)
			})
		}, func(app core.App) error {
			return eachIndex(app, indexes, func(c *core.Collection, i index) {
				c.RemoveIndex(i.name)
			})
		}
}

func eachIndex(app core.App, indexes []index, change func(*core.Collection, index)) error {
	for _, i := range indexes {
		c, err := app.FindCollectionByNameOrId(i.collection)
		if err != nil {
			return err
		}
		change(c, i)
		if err := app.Save(c); err != nil {
			return err
		}
	}
	return nil
}
