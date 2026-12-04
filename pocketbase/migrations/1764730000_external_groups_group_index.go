package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

// Groups read their external groups by groupId (policies, presenters and
// groups.list sorted by source), so index external_groups.groupId.
func init() {
	m.Register(func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("external_groups")
		if err != nil {
			return err
		}
		c.AddIndex("external_groups_group_id", false, "`groupId`, `createdAt`", "")
		return app.Save(c)
	}, func(app core.App) error {
		c, err := app.FindCollectionByNameOrId("external_groups")
		if err != nil {
			return err
		}
		c.RemoveIndex("external_groups_group_id")
		return app.Save(c)
	})
}
