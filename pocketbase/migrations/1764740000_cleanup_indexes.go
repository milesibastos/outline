package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	m "github.com/pocketbase/pocketbase/migrations"
)

// Indexes for the cleanup cron tasks: CleanupDeletedDocumentsTask looks for
// documents in the trash by deletedAt every hour, and
// CleanupDocumentInsightsTask and CleanupOAuthAuthorizationCodeTask prune by
// date and expiry, which no index covered.
var cleanupIndexes = []struct{ collection, name, columns, where string }{
	{"documents", "documents_deleted_at", "`deletedAt`", "`deletedAt` != ''"},
	{"document_insights", "document_insights_date", "`date`", ""},
	{"oauth_authorization_codes", "oauth_authorization_codes_expires_at", "`expiresAt`", ""},
}

func init() {
	m.Register(func(app core.App) error {
		for _, i := range cleanupIndexes {
			c, err := app.FindCollectionByNameOrId(i.collection)
			if err != nil {
				return err
			}
			c.AddIndex(i.name, false, i.columns, i.where)
			if err := app.Save(c); err != nil {
				return err
			}
		}
		return nil
	}, func(app core.App) error {
		for _, i := range cleanupIndexes {
			c, err := app.FindCollectionByNameOrId(i.collection)
			if err != nil {
				return err
			}
			c.RemoveIndex(i.name)
			if err := app.Save(c); err != nil {
				return err
			}
		}
		return nil
	})
}
