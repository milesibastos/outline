package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	m "github.com/pocketbase/pocketbase/migrations"
)

// Workspaces that earlier Go builds created at first sign-in missed what
// Outline's Team.setPreferences hook gives new workspaces: members may
// invite, and lastActiveAt starts at creation. Backfill only teams with
// neither, so teams copied by import-postgres keep their own preferences
// (Outline always sets lastActiveAt on create).
func init() {
	m.Register(func(app core.App) error {
		_, err := app.DB().NewQuery(`
			UPDATE teams SET
				preferences = json_set(
					CASE WHEN json_type(preferences) = 'object' THEN preferences ELSE '{}' END,
					'$.membersCanInvite', json('true')),
				lastActiveAt = createdAt
			WHERE lastActiveAt = ''
				AND (json_type(preferences) IS NOT 'object'
					OR json_type(preferences, '$.membersCanInvite') IS NULL)`).Execute()
		return err
	}, nil)
}
