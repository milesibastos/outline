package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	m "github.com/pocketbase/pocketbase/migrations"
)

// events.list pages a team's events newest first, so index
// (teamId, createdAt): SQLite then walks the index and stops after a page
// instead of sorting every event of the team.
func init() {
	m.Register(func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("events")
		if err != nil {
			return err
		}
		c.AddIndex("events_team_id_created_at", false, "`teamId`, `createdAt`", "")
		return app.Save(c)
	}, func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("events")
		if err != nil {
			return err
		}
		c.RemoveIndex("events_team_id_created_at")
		return app.Save(c)
	})
}
