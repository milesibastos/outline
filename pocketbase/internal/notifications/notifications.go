// Package notifications ports Outline's notifications.* and subscriptions.*
// API endpoints (server/routes/api/notifications, subscriptions) and the
// subscriptionCreator command, and the NotificationsProcessor and
// DocumentSubscriptionProcessor event processors with their tasks
// (RegisterTasks).
//
// notifications.unsubscribe, notifications.pixel and the GET form of
// subscriptions.delete are opened from emails without a session: a token
// signed with SECRET_KEY (internal/urls) stands in for it.
package notifications

import (
	"context"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

const (
	notificationsName = "notifications"
	subscriptionsName = "subscriptions"
)

// Audited are the collections this package writes with audit events. Pass
// them to events.Register once, with the app's other audited collections.
var Audited = []string{notificationsName, subscriptionsName}

// EventTypes are shared/types NotificationEventType: the notifications a
// user can receive, and the keys of their notification settings.
var EventTypes = present.NotificationEventTypes

// SubscriptionType is shared/types SubscriptionType.Document, the only event
// a user can subscribe to.
const SubscriptionType = "documents.update"

// Register binds the notifications.* and subscriptions.* endpoints. deps
// must already have its defaults applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	routes := []service.Route{
		{Name: "notifications.list", Fn: h.list},
		{Name: "notifications.update", Fn: h.update},
		{Name: "notifications.update_all", Fn: h.updateAll},
		{Name: "subscriptions.list", Fn: h.listSubscriptions},
		{Name: "subscriptions.info", Fn: h.subscriptionInfo},
		{Name: "subscriptions.create", Fn: h.createSubscription, Limit: &service.Limit{Requests: 25, Window: time.Minute}},
		{Name: "subscriptions.delete", Fn: h.deleteSubscription},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if deps.SecretKey == "" {
			se.App.Logger().Warn("SECRET_KEY is not set: unsubscribe and tracking links in emails will be refused")
		}
		service.Bind(se.Router, deps, routes)

		// Links in emails, served without a session.
		g := se.Router.Group("/api").Bind(api.Envelope())
		g.GET("/notifications.unsubscribe", h.unsubscribeLink)
		g.POST("/notifications.unsubscribe", h.unsubscribeOneClick)
		g.GET("/notifications.pixel", h.pixel)
		g.GET("/subscriptions.delete", h.unsubscribeDocumentLink).Bind(api.RateLimit(5, time.Minute, api.ByIP))
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// --- links from emails -----------------------------------------------------

// The links are signed with urls.UnsubscribeToken, DocumentUnsubscribeToken
// and PixelToken, and are not behind a session, CSRF included: POST
// notifications.unsubscribe is RFC 8058's one-click unsubscribe, which mail
// clients send without cookies.

// validToken compares a link's token with the expected one in constant time.
// Without SECRET_KEY every token is refused, as anyone could compute them.
func (h *handlers) validToken(got, want string) bool {
	return h.deps.SecretKey != "" && security.Equal(got, want)
}

// findLinkUser is User.scope("withTeam").findByPk(id, { rejectOnEmpty }) for
// a link from an email: a deleted user, or a user of a deleted workspace, is
// not found.
func findLinkUser(app core.App, id string) (user, team *core.Record, err error) {
	user, err = app.FindRecordById("users", id)
	if err != nil || !user.GetDateTime("deletedAt").IsZero() {
		return nil, nil, api.NotFoundError()
	}
	team, err = app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil || !team.GetDateTime("deletedAt").IsZero() {
		return nil, nil, api.NotFoundError()
	}
	return user, team, nil
}

// followOnClient answers a link without follow with a page that follows it
// in the browser (ctx.redirectOnClient(href + "&follow=true")). Emails leave
// follow out so that link scanners that fetch them do not act on them. It
// reports whether it answered. The page links to the URL setting, as the
// email does, so a proxy that rewrites the Host header does not break it.
func (h *handlers) followOnClient(e *core.RequestEvent) (bool, error) {
	if e.Request.URL.Query().Get("follow") != "" {
		return false, nil
	}
	href := auth.BaseURL(h.deps.Auth, e) + e.Request.URL.RequestURI() + "&follow=true"
	return true, api.RedirectOnClient(e, href)
}

// linkContext is createContext({ user, ip }) for a request made from an
// email link, with writes audited as the user under the event name.
func linkContext(e *core.RequestEvent, user *core.Record, event string) context.Context {
	ctx := reqctx.WithActor(e.Request.Context(), reqctx.Actor{
		UserID: user.Id, TeamID: user.GetString("teamId"), IP: e.RealIP(),
	})
	return reqctx.WithEvent(ctx, reqctx.EventOptions{Name: event})
}

// queryUUID reads a required uuid from the query string (z.uuid()).
func queryUUID(e *core.RequestEvent, key string) (string, error) {
	id, ok := urls.CanonicalUUID(e.Request.URL.Query().Get(key))
	if !ok {
		return "", api.ValidationError("%s: Invalid UUID", key)
	}
	return id, nil
}

// queryString reads a required string from the query string (z.string()).
func queryString(e *core.RequestEvent, key string) (string, error) {
	v := e.Request.URL.Query().Get(key)
	if v == "" {
		return "", api.ValidationError("%s: Invalid input: expected string, received undefined", key)
	}
	return v, nil
}
