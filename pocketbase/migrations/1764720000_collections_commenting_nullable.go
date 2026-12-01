package migrations

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	m "github.com/pocketbase/pocketbase/migrations"
)

// collections.commenting is a nullable boolean in Outline: null means the
// team's setting applies and only false turns comments off in the
// collection. A PocketBase bool field cannot hold null, so it read as false
// and would turn comments off in every collection. Store it as JSON
// instead, which keeps null, true and false apart. As the bool field could
// not tell an unset value from false, true carries over and false becomes
// null (comments follow the team setting, Outline's default).
func init() {
	m.Register(func(app core.App) error {
		return replaceCommenting(app, &core.JSONField{Name: "commenting", MaxSize: 16}, "true")
	}, func(app core.App) error {
		return replaceCommenting(app, &core.BoolField{Name: "commenting"}, "1")
	})
}

func replaceCommenting(app core.App, field core.Field, trueValue string) error {
	c, err := app.FindCollectionByNameOrId("collections")
	if err != nil {
		return err
	}
	var enabled []string
	err = app.DB().Select("id").From("collections").
		Where(dbx.NewExp("commenting IN (1, 'true', '1')")).Column(&enabled)
	if err != nil {
		return err
	}
	c.Fields.RemoveByName("commenting")
	if err := app.Save(c); err != nil {
		return err
	}
	c.Fields.Add(field)
	if err := app.Save(c); err != nil {
		return err
	}
	if len(enabled) == 0 {
		return nil
	}
	ids := make([]any, len(enabled))
	for i, id := range enabled {
		ids[i] = id
	}
	_, err = app.DB().Update("collections", dbx.Params{"commenting": trueValue}, dbx.In("id", ids...)).Execute()
	return err
}
