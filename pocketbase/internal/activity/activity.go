// Package activity ports Outline's events.list endpoint
// (server/routes/api/events): a workspace's activity stream, and its audit
// log for admins of a plan that has one. Events are written by
// internal/events.
package activity

import (
	"database/sql"
	"errors"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Register binds events.list.
func Register(app core.App, deps service.Deps) {
	routes := []service.Route{{Name: "events.list", Fn: listEvents}}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

// query is events.list's validated body.
type query struct {
	events                                  []string
	name, actorID, documentID, collectionID string
	auditLog                                bool
	sort, direction                         string
}

func readQuery(b api.Body) (q query, err error) {
	if q.events, _, err = api.Get[[]string](b, "events"); err != nil {
		return q, err
	}
	for _, name := range q.events {
		if !slices.Contains(events.ActivityNames, name) && !slices.Contains(events.AuditNames, name) {
			return q, api.ValidationError("events: Invalid input")
		}
	}
	if q.actorID, err = b.OptionalUUID("actorId"); err != nil {
		return q, err
	}
	if q.documentID, err = b.OptionalUUID("documentId"); err != nil {
		return q, err
	}
	if q.collectionID, err = b.OptionalUUID("collectionId"); err != nil {
		return q, err
	}
	if q.auditLog, err = b.Bool("auditLog", false); err != nil {
		return q, err
	}
	if q.name, err = b.String("name"); err != nil {
		return q, err
	}
	sort, set, err := api.Get[string](b, "sort")
	if err != nil {
		return q, err
	}
	if !set {
		sort = "createdAt"
	} else if sort != "name" && sort != "createdAt" {
		return q, api.ValidationError("sort: Invalid input")
	}
	q.sort = sort
	if q.direction, err = b.String("direction"); err != nil {
		return q, err
	}
	if q.direction != "ASC" {
		q.direction = "DESC"
	}
	return q, nil
}

// intersect is es-toolkit's intersection: the items of a also in b.
func intersect(a, b []string) []string {
	out := []string{}
	for _, s := range a {
		if slices.Contains(b, s) {
			out = append(out, s)
		}
	}
	return out
}

// findUser is User.findByPk: a user that is not deleted, or nil.
func findUser(app core.App, id string) (*core.Record, error) {
	u := &core.Record{}
	err := app.RecordQuery("users").
		AndWhere(dbx.HashExp{"id": id, "deletedAt": ""}).
		Limit(1).One(u)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

func listEvents(r *service.Request, b api.Body) error {
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	q, err := readQuery(b)
	if err != nil {
		return err
	}

	// The audit log is unreachable on the Community plan ("audit" is always
	// false there, whether cloud hosted or not); the branch is kept for parity
	// with Node.
	allowed := events.ActivityNames
	if q.auditLog {
		if !r.Actor.CanTeam("audit", false) {
			return api.AuthorizationError()
		}
		allowed = events.AuditNames
	}
	names := allowed
	if q.events != nil {
		names = intersect(allowed, q.events)
	}
	if q.name != "" && slices.Contains(names, q.name) {
		names = []string{q.name}
	}

	// Non-admins must name a document or collection, whose read policy
	// then applies (listAllEvents allows no one).
	if !r.Actor.IsAdmin() && q.documentID == "" && q.collectionID == "" {
		return api.AuthorizationError()
	}
	where := []dbx.Expression{
		dbx.HashExp{"teamId": r.Actor.TeamID()},
		dbx.Not(dbx.HashExp{"actorId": ""}),
		dbx.In("name", list.ToInterfaceSlice(names)...),
	}

	if q.actorID != "" {
		actor := r.Actor.User
		if q.actorID != actor.Id {
			if actor, err = findUser(r.E.App, q.actorID); err != nil {
				return err
			}
		}
		if !policy.CanUser(r.Actor, "readDetails", actor) {
			return api.AuthorizationError()
		}
		where = append(where, dbx.HashExp{"actorId": q.actorID})
	}
	if q.documentID != "" {
		if _, err := service.AuthorizeDocument(r.E.App, r.Actor, q.documentID, "read", false); err != nil {
			return err
		}
		where = append(where, dbx.HashExp{"documentId": q.documentID})
	}
	if q.collectionID != "" {
		if _, err := collections.Load(r, r.E.App, q.collectionID, "read", false); err != nil {
			return err
		}
		where = append(where, dbx.HashExp{"outlineCollectionId": q.collectionID})
	}

	// The (teamId, createdAt) index serves a team's newest events, but
	// without table statistics SQLite also walks it for a document,
	// collection or actor filter, reading every event of the team to fill a
	// page. The unary plus keeps those queries on their filter's index. The
	// id breaks ties between events created in the same millisecond, so
	// offset pages neither repeat nor skip events.
	order := q.sort
	if order == "createdAt" && (q.actorID != "" || q.documentID != "" || q.collectionID != "") {
		order = "+[[createdAt]]"
	}
	var found []*core.Record
	err = r.E.App.RecordQuery(events.Collection).AndWhere(dbx.And(where...)).
		OrderBy(order+" "+q.direction, "id "+q.direction).
		Offset(int64(p.Offset)).Limit(int64(p.Limit)).
		All(&found)
	if err != nil {
		return err
	}
	actorIDs := make([]string, len(found))
	for i, ev := range found {
		actorIDs[i] = ev.GetString("actorId")
	}

	// Deleted actors are included (paranoid: false).
	actors, err := present.ByID(r.E.App, "users", actorIDs)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(found))
	for i, ev := range found {
		data[i] = present.Event(ev, actors[ev.GetString("actorId")], q.auditLog)
	}
	return api.OK(r.E, map[string]any{"pagination": p.Info(), "data": data})
}
