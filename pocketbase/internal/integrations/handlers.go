// Package integrations ports the integrations.* endpoints
// (server/routes/api/integrations): the workspace's embeds, analytics and
// Slack posts, and each user's linked accounts.
package integrations

import (
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Collection is the integrations collection.
const Collection = "integrations"

// Audited are the collections these endpoints write.
var Audited = []string{Collection}

// Types and Services are IntegrationType and IntegrationService
// (shared/types/integrations.ts).
var (
	Types    = []string{"post", "command", "embed", "analytics", "linkedAccount", "import"}
	Services = []string{
		"diagrams", "grist", "slack", "google-analytics", "matomo", "umami", "github",
		"gitlab", "gitea", "linear", "figma", "notion", "markdown", "slab", "okf", "json",
	}
	// creatableServices is UserCreatableIntegrationService: the services
	// integrations.create accepts. The rest are created by their plugins'
	// OAuth flows.
	creatableServices = []string{"diagrams", "grist", "google-analytics", "matomo", "umami", "gitlab"}
)

// sortColumns are the Integration model's attributes, which integrations.list
// sorts by, mapped to their columns.
var sortColumns = map[string]string{
	"id": "id", "type": "type", "userId": "userId", "teamId": "teamId", "service": "service",
	"collectionId": "outlineCollectionId", "authenticationId": "authenticationId",
	"events": "events", "settings": "settings", "issueSources": "issueSources",
	"createdAt": "createdAt", "updatedAt": "updatedAt", "deletedAt": "deletedAt",
}

// Register binds the integrations.* endpoints. deps must already have its
// defaults applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	routes := []service.Route{
		{Name: "integrations.list", Fn: list},
		{Name: "integrations.create", Fn: create, Role: policy.RoleAdmin, Limit: &service.Limit{Requests: 25, Window: time.Minute}},
		{Name: "integrations.info", Fn: info},
		{Name: "integrations.update", Fn: update, Role: policy.RoleAdmin},
		{Name: "integrations.delete", Fn: remove},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

func list(r *service.Request, b api.Body) error {
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	direction, _ := b.String("direction")
	if direction != "ASC" {
		direction = "DESC"
	}
	sort, err := b.String("sort")
	if err != nil {
		return err
	}
	if sort == "" {
		sort = "updatedAt"
	}
	column, ok := sortColumns[sort]
	if !ok {
		return api.ValidationError("sort: Invalid sort parameter")
	}
	where := dbx.HashExp{"teamId": r.Actor.TeamID(), "deletedAt": ""}
	for _, key := range []string{"type", "service"} {
		values := Types
		if key == "service" {
			values = Services
		}
		v, ok, err := b.OneOf(key, values...)
		if err != nil {
			return err
		}
		if ok {
			where[key] = v
		}
	}

	// Linked accounts are the user's own, other integrations the
	// workspace's. Guests only receive embeds, which the editor needs.
	visible := dbx.NewExp("[[type]] != {:linked}", dbx.Params{"linked": policy.IntegrationTypeLinkedAccount})
	if r.Actor.IsGuest() {
		visible = dbx.HashExp{"type": policy.IntegrationTypeEmbed}
	}
	cond := dbx.And(where, dbx.Or(
		dbx.HashExp{"userId": r.Actor.ID(), "type": policy.IntegrationTypeLinkedAccount},
		visible,
	))

	var rows []*core.Record
	err = r.E.App.RecordQuery(Collection).AndWhere(cond).
		OrderBy("[[" + column + "]] " + direction).
		Offset(int64(p.Offset)).Limit(int64(p.Limit)).All(&rows)
	if err != nil {
		return err
	}
	var total int
	if err := r.E.App.RecordQuery(Collection).Select("count(*)").AndWhere(cond).Row(&total); err != nil {
		return err
	}
	data := make([]map[string]any, len(rows))
	for i, rec := range rows {
		data[i] = present.Integration(rec, r.Actor.User)
	}
	return api.OK(r.E, map[string]any{
		"pagination": p.Page(total),
		"data":       data,
		"policies":   policy.IntegrationPolicies(r.Actor, rows),
	})
}

func create(r *service.Request, b api.Body) error {
	typ, ok, err := b.OneOf("type", Types...)
	if err != nil {
		return err
	}
	if !ok {
		return api.ValidationError("type: Required")
	}
	svc, ok, err := b.OneOf("service", creatableServices...)
	if err != nil {
		return err
	}
	if !ok {
		return api.ValidationError("service: Required")
	}
	var settings map[string]any
	if b.Set("settings") {
		if settings, err = readSettings(b["settings"]); err != nil {
			return err
		}
	}
	if !policy.CanCreateIntegration(r.Actor) {
		return api.AuthorizationError()
	}

	c, err := r.E.App.FindCachedCollectionByNameOrId(Collection)
	if err != nil {
		return err
	}
	rec := records.New(c)
	rec.Load(map[string]any{
		"userId":  r.Actor.ID(),
		"teamId":  r.Actor.TeamID(),
		"service": svc,
		"type":    typ,
	})
	if settings != nil {
		rec.Set("settings", settings)
	}
	if err := r.E.App.SaveWithContext(r.Audited(reqctx.EventOptions{}), rec); err != nil {
		return err
	}
	return respond(r, rec)
}

func info(r *service.Request, b api.Body) error {
	rec, err := load(r, r.E.App, b, "read")
	if err != nil {
		return err
	}
	return respond(r, rec)
}

func update(r *service.Request, b api.Body) error {
	events, hasEvents, err := api.Get[[]string](b, "events")
	if err != nil {
		return err
	}
	var settings map[string]any
	if b.Set("settings") {
		if settings, err = readSettings(b["settings"]); err != nil {
			return err
		}
	}
	var rec *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if rec, err = load(r, tx, b, "update"); err != nil {
			return err
		}
		// Only Slack posts choose their events, from these two.
		if hasEvents && rec.GetString("type") == "post" {
			kept := []string{}
			for _, e := range events {
				if e == "documents.update" || e == "documents.publish" {
					kept = append(kept, e)
				}
			}
			rec.Set("events", kept)
		}
		if settings != nil {
			rec.Set("settings", settings)
		}
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), rec)
	})
	if err != nil {
		return err
	}
	return respond(r, rec)
}

// remove is integrations.delete, which soft-deletes the integration.
func remove(r *service.Request, b api.Body) error {
	err := r.E.App.RunInTransaction(func(tx core.App) error {
		rec, err := load(r, tx, b, "delete")
		if err != nil {
			return err
		}
		rec.Set("deletedAt", types.NowDateTime())
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "delete"}), rec)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// load finds the integration named by the body's id, which must not be
// deleted, and checks the actor may take the action on it.
func load(r *service.Request, app core.App, b api.Body, action string) (*core.Record, error) {
	id, err := b.UUID("id")
	if err != nil {
		return nil, err
	}
	rec, err := app.FindFirstRecordByFilter(Collection, "id = {:id} && deletedAt = ''", dbx.Params{"id": id})
	if err != nil {
		return nil, api.NotFoundError()
	}
	if !policy.CanIntegration(r.Actor, action, rec) {
		return nil, api.AuthorizationError()
	}
	return rec, nil
}

func respond(r *service.Request, rec *core.Record) error {
	return api.OK(r.E, map[string]any{
		"data":     present.Integration(rec, r.Actor.User),
		"policies": policy.IntegrationPolicies(r.Actor, []*core.Record{rec}),
	})
}
