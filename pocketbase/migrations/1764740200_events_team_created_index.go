package migrations

import m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

// events.list pages a team's events newest first, so index
// (teamId, createdAt): SQLite then walks the index and stops after a page
// instead of sorting every event of the team. Filtered pages keep their own
// index; see internal/activity.
func init() {
	m.Register(indexMigration([]index{
		{"events", "events_team_id_created_at", "`teamId`, `createdAt`", ""},
	}))
}
