package collections

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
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
	return c, err
}

// LoadPersonal is personalCollectionLoader: the actor's personal
// collection, created when the actor has none yet and may create one
// (createPersonalCollection). The creation is audited as
// collections.create, with ctx's actor.
func LoadPersonal(ctx context.Context, app core.App, actor *policy.Actor) (*core.Record, error) {
	if c, err := FindPersonal(app, actor); c != nil || err != nil {
		return c, err
	}
	if !policy.CanCreatePersonalCollection(actor) {
		return nil, api.AuthorizationError()
	}
	var personal *core.Record
	err := app.RunInTransaction(func(tx core.App) error {
		// Write transactions run one at a time on SQLite, which does the
		// work of Outline's advisory lock: look again inside it.
		c, err := FindPersonal(tx, actor)
		if c != nil || err != nil {
			personal = c
			return err
		}
		if c, err = records.NewIn(tx, collectionsName); err != nil {
			return err
		}
		first, err := firstIndex(tx, actor.TeamID())
		if err != nil {
			return err
		}
		index, err := fractional.Between("", first)
		if err != nil {
			return err
		}
		c.Load(map[string]any{
			"name":        "Personal",
			"teamId":      actor.TeamID(),
			"createdById": actor.ID(),
			"ownerId":     actor.ID(),
			"permission":  "",
			"sort":        defaultSort,
			"urlId":       urls.NewURLID(),
			"index":       index,
		})
		if err := tx.SaveWithContext(reqctx.WithEvent(ctx, reqctx.EventOptions{}), c); err != nil {
			return err
		}
		personal = c
		return ensureManager(ctx, tx, c.Id, actor.ID())
	})
	return personal, err
}
