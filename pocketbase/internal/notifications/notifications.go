// Package notifications ports Outline's notifications.* and subscriptions.*
// API endpoints (server/routes/api/notifications, subscriptions), the
// subscriptionCreator command and the unsubscribe and tracking tokens of
// NotificationSettingsHelper, SubscriptionHelper and Notification.
//
// notifications.unsubscribe, notifications.pixel and the GET form of
// subscriptions.delete are opened from emails without a session: a token
// signed with SECRET_KEY stands in for it.
package notifications

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"html"
	"net/http"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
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
		byIP := func(e *core.RequestEvent) string { return e.RealIP() }
		g := se.Router.Group("/api").Bind(api.Envelope())
		g.GET("/notifications.unsubscribe", h.unsubscribeLink)
		g.POST("/notifications.unsubscribe", h.unsubscribeOneClick)
		g.GET("/notifications.pixel", h.pixel)
		g.GET("/subscriptions.delete", h.unsubscribeDocumentLink).Bind(api.RateLimit(5, time.Minute, byIP))
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// --- tokens ----------------------------------------------------------------

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// UnsubscribeToken is NotificationSettingsHelper.unsubscribeToken: it lets
// a link turn off the user's notifications of an event type.
func UnsubscribeToken(secret, userID, eventType string) string {
	return sha256Hex(userID + "-" + secret + "-" + eventType)
}

// PixelToken is Notification.pixelToken: it lets an image in an email mark
// the notification as viewed.
func PixelToken(secret, notificationID string) string {
	return sha256Hex(notificationID + "-" + secret)
}

// DocumentUnsubscribeToken is SubscriptionHelper.unsubscribeToken: it lets
// a link unsubscribe the user from a document.
func DocumentUnsubscribeToken(secret, userID, documentID string) string {
	return sha256Hex(userID + "-" + secret + "-" + documentID)
}

// safeEqual compares tokens in constant time.
func safeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// --- links -----------------------------------------------------------------

// baseURL is env.URL, or the request's origin when URL is not set.
func (h *handlers) baseURL(e *core.RequestEvent) string {
	if h.deps.Auth.URL != "" {
		return h.deps.Auth.URL
	}
	return api.RequestScheme(e) + "://" + e.Request.Host
}

// teamURL is Team.url for the user's workspace.
func (h *handlers) teamURL(e *core.RequestEvent, user *core.Record) (string, error) {
	team, err := e.App.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		return "", err
	}
	if u := auth.TeamURL(h.deps.Auth, team); u != "" {
		return u, nil
	}
	return h.baseURL(e), nil
}

// followOnClient is ctx.redirectOnClient(href + "&follow=true"): links in
// emails leave out follow, so that link scanners that fetch them do not
// act on them, and a page in the browser follows them instead.
func followOnClient(e *core.RequestEvent) bool {
	if e.Request.URL.Query().Get("follow") != "" {
		return false
	}
	href := api.RequestScheme(e) + "://" + e.Request.Host + e.Request.URL.RequestURI() + "&follow=true"
	_ = e.HTML(http.StatusOK, `<html lang="en"><head><meta http-equiv="refresh" content="0;URL='`+html.EscapeString(href)+`'" /></head></html>`)
	return true
}

// linkContext is createContext({ user, ip }) for a request made from an
// email link, with writes audited as the user under the event name.
func linkContext(e *core.RequestEvent, user *core.Record, event string) context.Context {
	ctx := reqctx.WithActor(e.Request.Context(), reqctx.Actor{
		UserID: user.Id, TeamID: user.GetString("teamId"), IP: e.RealIP(),
	})
	return reqctx.WithEvent(ctx, reqctx.EventOptions{Name: event})
}
