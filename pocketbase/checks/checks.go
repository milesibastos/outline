// Package checks enforces the CHECK constraints of Outline's Postgres schema,
// which PocketBase collections cannot express. cmd/schemagen lists the CHECK
// constraints it finds, so a new one can be added here.
package checks

import (
	"strings"

	validation "ganigeorgiev.com/pocketbase/ozzo-validation/v4"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Register binds a validator for each of Outline's CHECK constraints to the
// record validation of app, so saving a record that breaks one fails as it
// would in Postgres.
func Register(app core.App) {
	app.OnRecordValidate("oauth_clients").BindFunc(func(e *core.RecordEvent) error {
		// oauth_clients_team_id_or_metadata_document:
		// ("teamId" IS NULL) = ("clientId" LIKE 'https://%')
		hasTeam := e.Record.GetString("teamId") != ""
		isMetadataDocument := strings.HasPrefix(e.Record.GetString("clientId"), "https://")
		if hasTeam == isMetadataDocument {
			return validation.Errors{
				"teamId": validation.NewError(
					"validation_oauth_client_team",
					"A client identified by a metadata document URL must not belong to a workspace, and a workspace client must not be identified by a URL.",
				),
			}
		}
		return e.Next()
	})

	app.OnRecordValidate("collections").BindFunc(func(e *core.RecordEvent) error {
		// collections_owner_id_private:
		// "ownerId" IS NULL OR "permission" IS NULL
		if e.Record.GetString("ownerId") != "" && e.Record.GetString("permission") != "" {
			return validation.Errors{
				"permission": validation.NewError(
					"validation_personal_collection_private",
					"A personal collection must be private.",
				),
			}
		}
		return e.Next()
	})
}
