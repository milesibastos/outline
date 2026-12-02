// Package views ports Outline's views.* API endpoints
// (server/routes/api/views): who viewed a document, and recording a view.
package views

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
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
	h := &handlers{deps: deps}
	routes := []service.Route{
		{Name: "views.list", Fn: h.list},
		{Name: "views.create", Fn: h.create, Limit: &service.Limit{Requests: 1000, Window: time.Hour}},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// listLimit is views.list's pagination({ defaultLimit: 100 }).
const listLimit = "100"

func (h *handlers) list(r *service.Request, b api.Body) error {
	documentID, err := b.UUID("documentId")
	if err != nil {
		return err
	}
	includeSuspended, err := b.Bool("includeSuspended", false)
	if err != nil {
		return err
	}
	if !b.Set("limit") && r.E.Request.URL.Query().Get("limit") == "" {
		b["limit"] = json.RawMessage(listLimit)
	}
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	d, err := service.AuthorizeDocument(r, r.E.App, documentID, "listViews")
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

func (h *handlers) create(r *service.Request, b api.Body) error {
	// auth({ type: AuthenticationType.APP }): API keys may not record views.
	if auth.CurrentAuthType(r.E) != auth.AuthTypeApp {
		return &api.Error{Status: http.StatusForbidden, ID: "authorization_error", Message: "Invalid authentication type"}
	}
	documentID, err := b.UUID("documentId")
	if err != nil {
		return err
	}
	var view *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := service.AuthorizeDocument(r, tx, documentID, "read")
		if err != nil {
			return err
		}
		view, err = incrementOrCreate(r, tx, h.deps.Events, d.Id)
		return err
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": present.View(view, r.Actor.User)})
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
		return view, tx.SaveWithContext(audited, view)
	}

	// The increment is not a create, so the event is written by hand, as
	// Event.createFromContext does in Node.
	view.Set("count", view.GetInt("count")+1)
	if err := tx.SaveWithContext(r.Ctx, view); err != nil {
		return nil, err
	}
	return view, events.Record(audited, tx, pub, view, "create", nil)
}
