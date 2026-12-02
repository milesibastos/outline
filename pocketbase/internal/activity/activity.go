// Package activity ports Outline's events.list endpoint
// (server/routes/api/events): a workspace's activity stream, and its audit
// log for admins of a plan that has one. Events are written by
// internal/events.
package activity

import (
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// ActivityEvents and AuditEvents are EventHelper.ACTIVITY_EVENTS and
// AUDIT_EVENTS: the events of the activity stream and of the audit log.
var (
	ActivityEvents = []string{
		"collections.create", "collections.delete", "collections.move",
		"collections.permission_changed", "collections.add_user", "collections.remove_user",
		"documents.publish", "documents.unpublish", "documents.archive", "documents.unarchive",
		"documents.move", "documents.delete", "documents.permanent_delete", "documents.restore",
		"documents.add_user", "documents.remove_user", "revisions.create", "users.create",
		"users.demote", "userMemberships.update",
	}
	AuditEvents = []string{
		"api_keys.create", "api_keys.delete", "authenticationProviders.update",
		"collections.create", "collections.update", "collections.permission_changed",
		"collections.move", "collections.add_user", "collections.remove_user",
		"collections.add_group", "collections.remove_group", "collections.delete",
		"documents.create", "documents.publish", "documents.unpublish", "documents.update",
		"documents.archive", "documents.unarchive", "documents.move", "documents.delete",
		"documents.permanent_delete", "documents.restore", "documents.add_user",
		"documents.remove_user", "documents.add_group", "documents.remove_group",
		"groups.create", "groups.update", "groups.delete", "oauthClients.create",
		"oauthClients.update", "oauthClients.delete", "passkeys.create", "passkeys.update",
		"passkeys.delete", "pins.create", "pins.update", "pins.delete", "revisions.create",
		"revisions.delete", "shares.create", "shares.update", "shares.revoke", "teams.update",
		"users.create", "users.update", "users.signin", "users.signout", "users.promote",
		"users.demote", "users.invite", "users.invite_accepted", "users.suspend",
		"users.activate", "users.delete", "fileOperations.create", "fileOperations.delete",
		"webhookSubscriptions.create", "webhookSubscriptions.update",
		"webhookSubscriptions.delete",
	}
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
	events, ok, err := api.Get[[]string](b, "events")
	if err != nil {
		return q, err
	}
	for _, name := range events {
		if !slices.Contains(ActivityEvents, name) && !slices.Contains(AuditEvents, name) {
			return q, api.ValidationError("events: Invalid input")
		}
	}
	if ok {
		q.events = events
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
	q.sort = "createdAt"
	if sort, set, err := api.Get[string](b, "sort"); err != nil {
		return q, err
	} else if set {
		if sort != "name" && sort != "createdAt" {
			return q, api.ValidationError("sort: Invalid input")
		}
		q.sort = sort
	}
	direction, err := b.String("direction")
	if err != nil {
		return q, err
	}
	q.direction = "DESC"
	if direction == "ASC" {
		q.direction = "ASC"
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

func listEvents(r *service.Request, b api.Body) error {
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	q, err := readQuery(b)
	if err != nil {
		return err
	}

	allowed := ActivityEvents
	if q.auditLog {
		if !policy.CanAudit(r.Actor) {
			return api.AuthorizationError()
		}
		allowed = AuditEvents
	}
	names := allowed
	if q.events != nil {
		names = intersect(allowed, q.events)
	}
	if q.name != "" && slices.Contains(names, q.name) {
		names = []string{q.name}
	}
	where := []dbx.Expression{
		dbx.HashExp{"teamId": r.Actor.TeamID()},
		dbx.Not(dbx.HashExp{"actorId": ""}),
		dbx.In("name", list.ToInterfaceSlice(names)...),
	}

	if q.actorID != "" {
		actor, err := r.E.App.FindRecordById("users", q.actorID)
		if err != nil || !policy.CanReadUserDetails(r.Actor, actor) {
			return api.AuthorizationError()
		}
		where = append(where, dbx.HashExp{"actorId": q.actorID})
	}
	// Non-admins must name a document or collection, whose read policy
	// then applies (listAllEvents allows no one).
	if !r.Actor.IsAdmin() && q.documentID == "" && q.collectionID == "" {
		return api.AuthorizationError()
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

	var events []*core.Record
	err = r.E.App.RecordQuery("events").AndWhere(dbx.And(where...)).
		OrderBy(q.sort + " " + q.direction).
		Offset(int64(p.Offset)).Limit(int64(p.Limit)).
		All(&events)
	if err != nil {
		return err
	}
	actorIDs := make([]string, len(events))
	for i, ev := range events {
		actorIDs[i] = ev.GetString("actorId")
	}
	// Deleted actors are included (paranoid: false).
	actors, err := present.ByID(r.E.App, "users", actorIDs)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(events))
	for i, ev := range events {
		data[i] = present.Event(ev, actors[ev.GetString("actorId")], q.auditLog)
	}
	return api.OK(r.E, map[string]any{"pagination": p.Info(), "data": data})
}
