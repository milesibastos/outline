// Package searches ports Outline's searches.* API endpoints
// (server/routes/api/searches): the actor's recent searches, which
// documents.search records in search_queries.
package searches

import (
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

const collection = "search_queries"

// Register binds the searches.* endpoints.
func Register(app core.App, deps service.Deps) {
	routes := []service.Route{
		{Name: "searches.list", Fn: list},
		{Name: "searches.update", Fn: update},
		{Name: "searches.delete", Fn: remove},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

func list(r *service.Request, b api.Body) error {
	source, err := b.String("source")
	if err != nil {
		return err
	}
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	where := dbx.HashExp{"teamId": r.Actor.TeamID(), "userId": r.Actor.ID()}
	if source != "" {
		where["source"] = source
	}
	var searches []*core.Record
	err = r.E.App.RecordQuery(collection).AndWhere(where).
		OrderBy("createdAt DESC").
		Offset(int64(p.Offset)).Limit(int64(p.Limit)).
		All(&searches)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(searches))
	for i, s := range searches {
		data[i] = present.SearchQuery(s)
	}
	return api.OK(r.E, map[string]any{"pagination": p.Info(), "data": data})
}

func update(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	score, ok, err := api.Get[float64](b, "score")
	switch {
	case err != nil:
		return err
	case !ok:
		return api.ValidationError("score: Required")
	case score < -1:
		return api.ValidationError("score: Too small: expected number to be >=-1")
	case score > 1:
		return api.ValidationError("score: Too big: expected number to be <=1")
	}

	search := &core.Record{}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		err := tx.RecordQuery(collection).
			AndWhere(dbx.HashExp{"id": id, "userId": r.Actor.ID()}).
			Limit(1).One(search)
		if errors.Is(err, sql.ErrNoRows) {
			return api.NotFoundError()
		}
		if err != nil {
			return err
		}
		search.Set("score", score)
		return tx.SaveWithContext(r.Ctx, search)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": present.SearchQuery(search)})
}

func remove(r *service.Request, b api.Body) error {
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	query, err := b.String("query")
	if err != nil {
		return err
	}
	where := dbx.HashExp{"userId": r.Actor.ID()}
	switch {
	case id != "":
		where["id"] = id
	case query != "":
		where["query"] = query
	default:
		return api.ValidationError("id or query is required")
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		var searches []*core.Record
		if err := tx.RecordQuery(collection).AndWhere(where).All(&searches); err != nil {
			return err
		}
		for _, s := range searches {
			if err := tx.DeleteWithContext(r.Ctx, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}
