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

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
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
		{Name: "shares.list", Fn: h.list},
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

// bindPublic binds the routes that also serve people who are not signed
// in, as auth({ optional: true }) or no auth at all.
func (h *handlers) bindPublic(r *router.Router[*core.RequestEvent]) {
	g := r.Group("/api").Bind(api.Envelope(), auth.OptionalUser(h.deps.Auth))
	g.POST("/shares.info", h.public(h.info))
	g.GET("/shares.sitemap", h.sitemap).Bind(api.RateLimit(25, time.Minute, api.ByIP))

	// The subscription endpoints have no auth middleware in Node, so a
	// session that would be refused, such as a suspended user's, does not
	// get in their way.
	anon := r.Group("/api").Bind(api.Envelope())
	anon.POST("/shares.subscribe", h.public(h.subscribe)).Bind(api.RateLimit(10, time.Hour, api.ByIP))
	anon.GET("/shares.confirmSubscription", h.confirmSubscription).Bind(api.RateLimit(10, time.Minute, api.ByIP))
	anon.GET("/shares.unsubscribe", h.unsubscribeLink)
	anon.POST("/shares.unsubscribe", h.unsubscribeOneClick)
}

// publicHandler serves a route whose request may have no actor.
type publicHandler func(r *service.Request, b api.Body) error

// public reads the body and builds the request of a route that may be
// anonymous: Actor is nil without a session.
func (h *handlers) public(fn publicHandler) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		b, err := api.ReadBody(e)
		if err != nil {
			return err
		}
		if user, _ := auth.CurrentUser(e); user != nil {
			return fn(service.NewRequest(e, h.deps), b)
		}
		ctx := reqctx.WithActor(e.Request.Context(), reqctx.Actor{IP: e.RealIP()})
		return fn(&service.Request{
			E:   e,
			Ctx: ctx,
			Present: &present.Presenter{
				App:        e.App,
				Content:    h.deps.Content,
				APIVersion: present.APIVersion(e.Request.Header.Get("x-api-version")),
			},
		}, b)
	}
}
