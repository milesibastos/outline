// Package teams ports the workspace endpoints of the Node server:
// teams.* (and its old name team.update), installation.* and
// authenticationProviders.* (server/routes/api/{teams,installation,
// authenticationProviders}), with teamUpdater and teamCreator.
//
// Workspace settings are validated here as the Team and TeamDomain model
// validators do, before the save: name, description, avatar URL, subdomain,
// default role, MCP guidance and allowed domains. On a cloud-hosted
// deployment a workspace keeps up to ten allowed domains; Outline's list of
// public email providers that may not be allowed is not ported.
//
// Two Team model hooks are record hooks on teams: a changed subdomain is
// kept in previousSubdomains (the last three), and a replaced avatar that
// was an attachment of the workspace is deleted by DeleteAttachmentTask.
//
// Every workspace is on the Community plan, so the group sync, audit log and
// share expiry settings that need a paid plan are refused as in a
// self-hosted Outline, and no group sync provider is registered.
package teams

import (
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// audited are the collections these endpoints write with audit events that
// no other group audits. Teams are audited with collections.Audited.
var audited = []string{"team_domains", "authentication_providers"}

// Register binds the Team model's hooks, auditing for the collections only
// these endpoints write, and the endpoints. deps must already have its
// defaults applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps, cfg: deps.Auth}
	events.Register(app, deps.Events, audited...)
	bindHooks(app, deps)
	perMinute := func(n int) *service.Limit { return &service.Limit{Requests: n, Window: time.Minute} }
	perHour := func(n int) *service.Limit { return &service.Limit{Requests: n, Window: time.Hour} }
	routes := []service.Route{
		{Name: "team.update", Fn: h.update, Limit: perMinute(25)},
		{Name: "teams.update", Fn: h.update, Limit: perMinute(25)},
		{Name: "teams.requestDelete", Fn: h.requestDelete, Limit: perHour(5)},
		{Name: "teams.delete", Fn: h.delete, Limit: perHour(10)},
		{Name: "teams.create", Fn: h.create, Limit: perHour(5)},
		{Name: "authenticationProviders.info", Fn: h.providerInfo, Role: policy.RoleAdmin},
		{Name: "authenticationProviders.update", Fn: h.providerUpdate, Role: policy.RoleAdmin},
		{Name: "authenticationProviders.startGroupSync", Fn: h.providerStartGroupSync, Role: policy.RoleAdmin},
		{Name: "authenticationProviders.delete", Fn: h.providerDelete, Role: policy.RoleAdmin},
		{Name: "authenticationProviders.list", Fn: h.providerList, Role: policy.RoleAdmin},
	}
	// installation.* is only mounted in a self-hosted deployment.
	if !deps.Auth.CloudHosted {
		routes = append(routes, service.Route{Name: "installation.info", Fn: h.installationInfo})
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		if !deps.Auth.CloudHosted {
			// The first workspace is created before anyone can sign in.
			se.Router.POST("/api/installation.create", h.installationCreate).Bind(api.Envelope())
		}
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
	cfg  auth.Config
}

// requireApp refuses a request made with an API key, as auth({ type:
// AuthenticationType.APP }) does for routes that change how people sign in.
func requireApp(r *service.Request) error {
	if auth.CurrentAuthType(r.E) != auth.AuthTypeApp {
		return &api.Error{Status: 403, ID: "authorization_error", Message: "Invalid authentication type"}
	}
	return nil
}

// teamDomains returns the names of the workspace's allowed domains, oldest
// first.
func teamDomains(app core.App, teamID string) ([]string, error) {
	names := []string{}
	err := app.DB().Select("name").From("team_domains").
		Where(dbx.HashExp{"teamId": teamID}).OrderBy("createdAt ASC", "id ASC").Column(&names)
	return names, err
}

// presentTeam is presentTeam for a response. domains are the workspace's
// allowed domains, or nil to leave them out.
func (h *handlers) presentTeam(e *core.RequestEvent, team *core.Record, domains []string) map[string]any {
	return present.Team(team, present.TeamInfo{
		URL:            auth.TeamURL(e, h.cfg, team),
		EmailEnabled:   mail.Enabled(e.App),
		AllowedDomains: domains,
	})
}
