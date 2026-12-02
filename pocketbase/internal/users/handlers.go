// Package users ports the users.* and userMemberships.* endpoints
// (server/routes/api/users, server/routes/api/userMemberships), the User
// model's hooks that guard role changes, and the invites of
// server/commands/userInviter.ts.
//
// Emails (invites, email change and account deletion confirmations) are
// scheduled as Outline's EmailTask jobs, {templateName, props}, which the
// email port sends.
package users

import (
	"html"
	"net/http"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

const collectionName = "users"

// Register audits writes to users (events.Register), and binds the User
// model's hooks and the users.* and userMemberships.* endpoints. Writes to
// memberships (user_permissions) are audited by collections.Audited. deps
// must have its defaults filled (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	events.Register(app, deps.Events, collectionName)
	bindHooks(app)
	perHour := func(n int) *service.Limit { return &service.Limit{Requests: n, Window: time.Hour} }
	routes := []service.Route{
		{Name: "users.list", Fn: h.list},
		{Name: "users.info", Fn: h.info},
		{Name: "users.update", Fn: h.update},
		{Name: "users.updateEmail", Fn: h.requestEmailUpdate, Limit: perHour(10)},
		{Name: "users.update_role", Fn: h.updateRole, Role: policy.RoleAdmin},
		{Name: "users.suspend", Fn: h.suspend},
		{Name: "users.activate", Fn: h.activate},
		{Name: "users.invite", Fn: h.invite, Limit: perHour(50)},
		{Name: "users.resendInvite", Fn: h.resendInvite},
		{Name: "users.requestDelete", Fn: h.requestDelete, Limit: perHour(5)},
		{Name: "users.delete", Fn: h.delete, Limit: perHour(10)},
		{Name: "users.notificationsSubscribe", Fn: h.notifications(true)},
		{Name: "users.notificationsUnsubscribe", Fn: h.notifications(false)},
		{Name: "userMemberships.list", Fn: h.listMemberships},
		{Name: "userMemberships.update", Fn: h.updateMembership},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		bindConfirmEmailUpdate(se, h)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// defaultLanguage is DEFAULT_LANGUAGE.
func (h *handlers) defaultLanguage() string {
	if l := h.deps.Auth.DefaultLanguage; l != "" {
		return l
	}
	return "en_US"
}

// present is presentUser for the actor: details when the actor may read
// them.
func (h *handlers) present(r *service.Request, u *core.Record) map[string]any {
	return present.UserWith(u, present.UserOptions{
		IncludeDetails:  policy.CanUser(r.Actor, "readDetails", u),
		DefaultLanguage: h.defaultLanguage(),
	})
}

// respond answers with a user and the actor's policy on them.
func (h *handlers) respond(r *service.Request, u *core.Record) error {
	return api.OK(r.E, map[string]any{
		"data":     h.present(r, u),
		"policies": policy.UserPolicies(r.Actor, []*core.Record{u}),
	})
}

// findUser is User.findByPk: a user that is not deleted, or nil.
func findUser(app core.App, id string) (*core.Record, error) {
	if id == "" {
		return nil, nil
	}
	recs, err := app.FindRecordsByFilter(collectionName, "id = {:id} && deletedAt = ''", "", 1, 0, dbx.Params{"id": id})
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	return recs[0], nil
}

// mustFindUser is findByPk with rejectOnEmpty: a missing user is not found.
func mustFindUser(app core.App, id string) (*core.Record, error) {
	u, err := findUser(app, id)
	if err == nil && u == nil {
		err = api.NotFoundError()
	}
	return u, err
}

// saveUser loads a user in a transaction, checks the actor may take the
// action on them, changes them with edit and saves them audited under the
// event name ("users.<event>", "users.update" when empty).
func (h *handlers) saveUser(r *service.Request, id, action, event string, edit func(tx core.App, u *core.Record) error) (*core.Record, error) {
	var u *core.Record
	err := r.E.App.RunInTransaction(func(tx core.App) error {
		var err error
		if u, err = mustFindUser(tx, id); err != nil {
			return err
		}
		if !policy.CanUser(r.Actor, action, u) {
			return api.AuthorizationError()
		}
		if err := edit(tx, u); err != nil {
			return err
		}
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: event}), u)
	})
	return u, err
}

// targetID reads the optional id of the user an endpoint acts on, the actor
// by default.
func targetID(r *service.Request, b api.Body) (string, error) {
	id, err := b.OptionalUUID("id")
	if id == "" && err == nil {
		id = r.Actor.ID()
	}
	return id, err
}

// --- users.info ------------------------------------------------------------

func (h *handlers) info(r *service.Request, b api.Body) error {
	id, err := targetID(r, b)
	if err != nil {
		return err
	}
	u, err := findUser(r.E.App, id)
	if err != nil {
		return err
	}
	if !policy.CanUser(r.Actor, "read", u) {
		return api.AuthorizationError()
	}
	return h.respond(r, u)
}

// --- users.update ----------------------------------------------------------

func (h *handlers) update(r *service.Request, b api.Body) error {
	id, err := targetID(r, b)
	if err != nil {
		return err
	}
	in, err := readProfile(b)
	if err != nil {
		return err
	}
	u, err := h.saveUser(r, id, "update", "", func(_ core.App, u *core.Record) error { return in.apply(u) })
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": h.present(r, u)})
}

// --- users.notificationsSubscribe and users.notificationsUnsubscribe -------

func (h *handlers) notifications(subscribe bool) service.Handler {
	return func(r *service.Request, b api.Body) error {
		eventType, set, err := b.OneOf("eventType", present.NotificationEventTypes...)
		if err != nil {
			return err
		}
		types := present.NotificationEventTypes
		if set {
			types = []string{eventType}
		}
		u, err := h.saveUser(r, r.Actor.ID(), "update", "", func(_ core.App, u *core.Record) error {
			settings := jsonObject[any](u, "notificationSettings")
			for _, t := range types {
				settings[t] = subscribe
			}
			u.Set("notificationSettings", settings)
			return nil
		})
		if err != nil {
			return err
		}
		return api.OK(r.E, map[string]any{"data": h.present(r, u)})
	}
}

// jsonObject reads a JSON object field, empty when it is not set.
func jsonObject[V any](rec *core.Record, field string) map[string]V {
	out := map[string]V{}
	_ = rec.UnmarshalJSONField(field, &out)
	if out == nil {
		out = map[string]V{}
	}
	return out
}

// --- users.updateEmail (GET) -----------------------------------------------

// bindConfirmEmailUpdate binds the link of the email change confirmation,
// GET /api/users.updateEmail, behind the same middleware as the other
// endpoints and only for signed-in sessions (not API keys).
func bindConfirmEmailUpdate(se *core.ServeEvent, h *handlers) {
	se.Router.GET("/api/users.updateEmail", func(e *core.RequestEvent) error {
		b, err := api.ReadBody(e)
		if err != nil {
			return err
		}
		return h.confirmEmailUpdate(service.NewRequest(e, h.deps), b)
	}).Bind(
		api.Envelope(),
		auth.RequireUser(h.deps.Auth),
		auth.RequireAppSession(),
		api.RateLimit(10, time.Hour, func(e *core.RequestEvent) string {
			user, _ := auth.CurrentUser(e)
			return "user:" + user.Id
		}),
	)
}

// redirectOnClient is ctx.redirectOnClient for a GET: a page that follows
// the link from the browser, so link scanners that do not run pages do
// not.
func redirectOnClient(e *core.RequestEvent, url string) error {
	return e.HTML(http.StatusOK, `<html lang="en"><head><meta http-equiv="refresh" content="0;URL='`+html.EscapeString(url)+`'" /></head></html>`)
}
