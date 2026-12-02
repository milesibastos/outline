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
var EventTypes = []string{
	"documents.publish", "documents.update", "documents.add_user", "documents.add_owner",
	"collections.add_user", "collections.add_owner", "groups.add_user", "groups.remove_user",
	"revisions.create", "collections.create", "comments.create", "comments.resolve",
	"reactions.create", "documents.mentioned", "comments.mentioned", "documents.group_mentioned",
	"comments.group_mentioned", "emails.invite_accepted", "emails.onboarding", "emails.features",
	"emails.export_completed", "access_requests.create",
}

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
func validToken(got, want string) bool { return security.Equal(got, want) }

// teamURL is Team.url for the user's workspace.
func (h *handlers) teamURL(e *core.RequestEvent, user *core.Record) (string, error) {
	team, err := e.App.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		return "", err
	}
	return auth.TeamBaseURL(e, h.deps.Auth, team), nil
}

// followOnClient answers a link without follow with a page that follows it
// in the browser (ctx.redirectOnClient(href + "&follow=true")). Emails leave
// follow out so that link scanners that fetch them do not act on them. It
// reports whether it answered.
func followOnClient(e *core.RequestEvent) (bool, error) {
	if e.Request.URL.Query().Get("follow") != "" {
		return false, nil
	}
	href := api.RequestScheme(e) + "://" + e.Request.Host + e.Request.URL.RequestURI() + "&follow=true"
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
