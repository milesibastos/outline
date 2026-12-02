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
	Types = []string{
		policy.IntegrationTypePost, policy.IntegrationTypeCommand, policy.IntegrationTypeEmbed,
		policy.IntegrationTypeAnalytics, policy.IntegrationTypeLinkedAccount, policy.IntegrationTypeImport,
	}
	Services = []string{
		"diagrams", "grist", "slack", "google-analytics", "matomo", "umami", "github",
		"gitlab", "gitea", "linear", "figma", "notion", "markdown", "slab", "okf", "json",
	}

	// creatableServices is UserCreatableIntegrationService: the services
	// integrations.create accepts. The rest are created by their plugins'
	// OAuth flows.
	creatableServices = []string{"diagrams", "grist", "google-analytics", "matomo", "umami", "gitlab"}
)

// sortColumns are the Integration model's attributes, which
// integrations.list sorts by.
var sortColumns = []string{
	"id", "type", "userId", "teamId", "service", "collectionId", "authenticationId",
	"events", "settings", "issueSources", "createdAt", "updatedAt", "deletedAt",
}

// nullableColumns are the sort columns that hold NULL, which PocketBase
// stores as "".
var nullableColumns = map[string]bool{"userId": true, "outlineCollectionId": true, "authenticationId": true}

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
	sort, direction, err := api.ReadSort(b, "updatedAt", sortColumns)
	if err != nil {
		return err
	}

	// collectionId is renamed in PocketBase (see doc.go).
	column := sort
	if column == "collectionId" {
		column = "outlineCollectionId"
	}
	col := "[[" + column + "]]"
	order := []string{col + " " + direction}

	// Postgres orders NULLs last ascending and first descending.
	if nullableColumns[column] {
		order = []string{col + " = '' " + direction, col + " " + direction}
	}
	where := dbx.HashExp{"teamId": r.Actor.TeamID(), "deletedAt": ""}
	if typ, ok, err := b.OneOf("type", Types...); err != nil {
		return err
	} else if ok {
		where["type"] = typ
	}
	if svc, ok, err := b.OneOf("service", Services...); err != nil {
		return err
	} else if ok {
		where["service"] = svc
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
		OrderBy(order...).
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
	settings, err := readSettings(b)
	if err != nil {
		return err
	}
	if !policy.CanCreateIntegration(r.Actor) {
		return api.AuthorizationError()
	}

	rec, err := records.NewIn(r.E.App, Collection)
	if err != nil {
		return err
	}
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
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	rec, err := load(r, r.E.App, id, "read")
	if err != nil {
		return err
	}
	return respond(r, rec)
}

func update(r *service.Request, b api.Body) error {
	// Read in the schema's key order, so the first invalid key is reported.
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	settings, err := readSettings(b)
	if err != nil {
		return err
	}
	events, hasEvents, err := api.Get[[]string](b, "events")
	if err != nil {
		return err
	}
	var rec *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if rec, err = load(r, tx, id, "update"); err != nil {
			return err
		}

		// Only Slack posts choose their events, from these two.
		if hasEvents && rec.GetString("type") == policy.IntegrationTypePost {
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

		// Like Sequelize, an update that changes nothing is not saved and
		// records no event.
		if !records.Changed(rec) {
			return nil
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
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		rec, err := load(r, tx, id, "delete")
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

// load finds the integration with the id, which must not be deleted, and
// checks the actor may take the action on it.
func load(r *service.Request, app core.App, id, action string) (*core.Record, error) {
	rec, err := records.FindByPk(app, Collection, id, false)
	if err != nil {
		return nil, err
	}
	if rec == nil {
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
