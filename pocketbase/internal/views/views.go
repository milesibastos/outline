// Package views ports Outline's views.* API endpoints
// (server/routes/api/views): who viewed a document, and recording a view.
package views

import (
	"database/sql"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Audited are the collections the views.* endpoints audit (views.create).
var Audited = []string{"views"}

// Register binds the views.* endpoints. The app must audit Audited
// (events.Register).
func Register(app core.App, deps service.Deps) {
	routes := []service.Route{
		{Name: "views.list", Fn: list},
		{Name: "views.create", Fn: create(deps.Events), Limit: &service.Limit{Requests: 1000, Window: time.Hour}, AppOnly: true},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

func list(r *service.Request, b api.Body) error {
	documentID, err := b.UUID("documentId")
	if err != nil {
		return err
	}
	includeSuspended, err := b.Bool("includeSuspended", false)
	if err != nil {
		return err
	}

	// Node validates this route's body before pagination(), so the limit
	// is read after it rather than with service.Route.Paginate.
	p, err := api.PaginateDefault(r.E, b, 100)
	if err != nil {
		return err
	}
	d, err := service.AuthorizeDocument(r.E.App, r.Actor, documentID, "listViews", false)
	if err != nil {
		return err
	}
	if !d.GetBool("insightsEnabled") {
		return api.ValidationError("Insights are not enabled for this document")
	}

	// View.findByDocument: the user is a required, paranoid include.
	users := "u.id = [[views.userId]] AND u.deletedAt = ''"
	if !includeSuspended {
		users += " AND u.suspendedAt = ''"
	}
	var views []*core.Record
	err = r.E.App.RecordQuery("views").
		InnerJoin("users u", dbx.NewExp(users)).
		AndWhere(dbx.HashExp{"views.documentId": d.Id}).
		OrderBy("views.updatedAt DESC", "views.id ASC").
		Offset(int64(p.Offset)).Limit(int64(p.Limit)).
		All(&views)
	if err != nil {
		return err
	}
	ids := make([]string, len(views))
	for i, v := range views {
		ids[i] = v.GetString("userId")
	}
	byID, err := present.ByID(r.E.App, "users", ids)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(views))
	for i, v := range views {
		data[i] = present.View(v, byID[v.GetString("userId")])
	}
	return api.OK(r.E, map[string]any{"pagination": p.Info(), "data": data})
}

func create(pub events.Publisher) service.Handler {
	return func(r *service.Request, b api.Body) error {
		documentID, err := b.UUID("documentId")
		if err != nil {
			return err
		}
		d, err := service.AuthorizeDocument(r.E.App, r.Actor, documentID, "read", false)
		if err != nil {
			return err
		}
		var view *core.Record
		err = r.E.App.RunInTransaction(func(tx core.App) error {
			view, err = incrementOrCreate(r, tx, pub, d.Id)
			return err
		})
		if err != nil {
			return err
		}
		return api.OK(r.E, map[string]any{"data": present.View(view, r.Actor.User)})
	}
}

// incrementOrCreate is View.incrementOrCreate: it counts one more view of
// the document by the actor, creating the record on the first view. Both
// write a views.create event.
func incrementOrCreate(r *service.Request, tx core.App, pub events.Publisher, documentID string) (*core.Record, error) {
	audited := r.Audited(reqctx.EventOptions{})
	view := &core.Record{}
	err := tx.RecordQuery("views").
		AndWhere(dbx.HashExp{"documentId": documentID, "userId": r.Actor.ID()}).
		Limit(1).One(view)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		view, err = records.NewIn(tx, "views")
		if err != nil {
			return nil, err
		}
		view.Load(map[string]any{"documentId": documentID, "userId": r.Actor.ID(), "count": 1})
		return view, tx.WithContext(audited).Save(view)
	}

	// The increment is not a create, so the event is written by hand, as
	// Event.createFromContext does in Node.
	view.Set("count", view.GetInt("count")+1)
	if err := tx.WithContext(r.Ctx).Save(view); err != nil {
		return nil, err
	}
	return view, events.Record(audited, tx, pub, view, "create", nil)
}
