package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

// Workspaces that earlier Go builds created at first sign-in missed what
// Outline's Team.setPreferences hook gives new workspaces: members may
// invite, and lastActiveAt starts at creation. Backfill only teams with
// neither, so teams copied by import-postgres keep their own preferences
// (Outline sets lastActiveAt on create and on every request). A Node team
// that was never active since lastActiveAt was added would match too, and
// gets what Outline gives new teams.
func init() {
	m.Register(func(app core.App) error {
		_, err := app.DB().NewQuery(`
			UPDATE teams SET
				preferences = json_patch(ifnull(preferences, '{}'), '{"membersCanInvite":true}'),
				lastActiveAt = createdAt
			WHERE lastActiveAt = '' AND json_type(preferences, '$.membersCanInvite') IS NULL`).Execute()
		return err
	}, nil)
}
