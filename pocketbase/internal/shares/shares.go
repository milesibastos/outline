// Package shares ports Outline's shares.* API endpoints
// (server/routes/api/shares), the public links to a document or a
// collection, with server/commands/shareLoader.ts, which finds the share a
// public page shows and the shares of a document. LoadPublic gives it to
// the other endpoint groups that serve public content.
//
// A share is public once published, until it is revoked or expires. Its
// policies are in internal/policy/share.go and its presenter in
// internal/present/share.go. Documents and collections a viewer cannot read
// are presented with present.PublicDocument and PublicCollection.
//
// shares.info, shares.sitemap and the subscription endpoints also serve
// people who are not signed in. The other endpoints need a session.
package shares

import (
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// sharesName is the shares collection. Its writes are audited through
// documents.Audited.
const sharesName = "shares"

// Config is what the share endpoints need besides service.Deps.
type Config struct {
	// Files signs the attachment URLs of shared content.
	Files files.Config
}

// ConfigFromEnv reads Config from the environment.
func ConfigFromEnv() Config {
	return Config{Files: files.ConfigFromEnv()}
}

type handlers struct {
	deps service.Deps
	cfg  Config
}

// Register binds the shares.* endpoints. deps must already have its
// defaults applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps, cfg Config) {
	h := &handlers{deps: deps, cfg: cfg}
	perMinute25 := &service.Limit{Requests: 25, Window: time.Minute}
	routes := []service.Route{
		{Name: "shares.info", Fn: h.info, Optional: true},
		{Name: "shares.list", Fn: h.list, Paginate: true},
		{Name: "shares.create", Fn: h.create, Limit: perMinute25},
		{Name: "shares.update", Fn: h.update},
		{Name: "shares.revoke", Fn: h.revoke},
	}
	app.OnRecordValidate(sharesName).BindFunc(validateURLID)
	app.OnRecordCreate(subscriptionsName).BindFunc(checkIPLimit)
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		h.bindPublic(se.Router)
		return se.Next()
	})
}

// bindPublic binds the routes besides shares.info that serve people who
// are not signed in.
func (h *handlers) bindPublic(r *router.Router[*core.RequestEvent]) {
	identify := auth.RateLimitIdentifiers(h.deps.Auth)
	g := r.Group("/api").Bind(api.Envelope(), auth.OptionalUser(h.deps.Auth))
	g.GET("/shares.sitemap", h.sitemap).Bind(api.RateLimit(25, time.Minute, identify))

	// The subscription endpoints have no auth middleware in Node, so a
	// session that would be refused, such as a suspended user's, does not
	// get in their way.
	anon := r.Group("/api").Bind(api.Envelope())
	anon.POST("/shares.subscribe", h.anonymous(h.subscribe)).Bind(api.RateLimit(10, time.Hour, identify))
	anon.GET("/shares.confirmSubscription", h.confirmSubscription).Bind(api.RateLimit(10, time.Minute, identify))
	anon.GET("/shares.unsubscribe", h.unsubscribeLink)
	anon.POST("/shares.unsubscribe", h.unsubscribeOneClick)
}

// anonymous serves a route without auth middleware: its request has no
// actor, whatever session it carries.
func (h *handlers) anonymous(fn service.Handler) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		b, err := api.ReadBody(e)
		if err != nil {
			return err
		}
		return fn(service.NewRequest(e, h.deps), b)
	}
}
