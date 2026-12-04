package collections

import (
	"database/sql"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// FindPersonal is Collection.findPersonal: the actor's personal collection,
// or nil when the actor has none.
func FindPersonal(app core.App, actor *policy.Actor) (*core.Record, error) {
	c := &core.Record{}
	err := app.RecordQuery(collectionsName).
		AndWhere(dbx.HashExp{"ownerId": actor.ID(), "teamId": actor.TeamID(), "deletedAt": ""}).
		Limit(1).One(c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// LoadPersonal is personalCollectionLoader: the actor's personal
// collection, created in app (which may be the request's transaction) when
// the actor has none yet and may create one (createPersonalCollection).
func LoadPersonal(r *service.Request, app core.App) (*core.Record, error) {
	if c, err := FindPersonal(app, r.Actor); c != nil || err != nil {
		return c, err
	}
	if !policy.CanCreatePersonalCollection(r.Actor) {
		return nil, api.AuthorizationError()
	}
	var personal *core.Record
	err := app.RunInTransaction(func(tx core.App) error {
		// Write transactions run one at a time on SQLite, which does the
		// work of Outline's advisory lock: look again inside one.
		c, err := FindPersonal(tx, r.Actor)
		if c == nil && err == nil {
			c, err = insert(r, tx, map[string]any{
				"name":       "Personal",
				"ownerId":    r.Actor.ID(),
				"permission": "",
				"sort":       ColumnSort(),
			})
		}
		personal = c
		return err
	})
	if err != nil {
		// The collection was rolled back with the transaction.
		return nil, err
	}
	return personal, nil
}
