// Package collab connects the Go server to the collaboration sidecar, the
// small Node process in server/sidecar that runs Outline's Y.js collaboration
// (Hocuspocus) and ProseMirror conversions without Postgres or Redis.
//
// The sidecar holds no data. It asks this package, over internal routes
// authenticated with SIDECAR_SECRET, who a connection belongs to and what it
// may do, and it loads and saves documents.state through it:
//
//	POST /internal/collaboration.authenticate  token -> user, access, generation
//	POST /internal/collaboration.load          the document's state or content
//	POST /internal/collaboration.initialize    the first state of a document
//	POST /internal/collaboration.store         a collaborative save
//	POST /internal/collaboration.view          a user is editing the document
//
// The web app keeps connecting to /collaboration/<room> on Outline's own
// origin, which is proxied to the sidecar.
//
// Permissions are Outline's document policies (internal/policy), through
// Config.Authorize.
package collab

import (
	"crypto/subtle"
	"net/http"
	"os"
	"strings"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Access is what a user may do with a document.
type Access struct {
	Read   bool
	Update bool
}

// Authorizer decides what user may do with doc. user is a record of the users
// collection and doc one of documents, deleted or not.
type Authorizer func(app core.App, user, doc *core.Record) (Access, error)

// Config holds the settings of the sidecar connection.
type Config struct {
	// Secret authenticates the sidecar and this server to each other
	// (SIDECAR_SECRET). Without it the internal routes refuse every request.
	Secret string
	// SidecarURL is where the sidecar listens (SIDECAR_URL).
	SidecarURL string
	// Auth is the sign-in configuration, used to verify the tokens that
	// collaboration connections present.
	Auth auth.Config
	// Authorize decides what a user may do with a document. Nil means
	// DefaultAuthorize.
	Authorize Authorizer
	// Publisher receives the documents.update events of collaborative saves.
	// Nil discards them.
	Publisher events.Publisher
}

// DefaultSidecarURL is where the sidecar listens unless SIDECAR_URL says
// otherwise.
const DefaultSidecarURL = "http://127.0.0.1:3002"

// ConfigFromEnv reads Config from the environment.
func ConfigFromEnv() Config {
	return Config{
		Secret:     os.Getenv("SIDECAR_SECRET"),
		SidecarURL: strings.TrimRight(os.Getenv("SIDECAR_URL"), "/"),
		Auth:       auth.ConfigFromEnv(),
	}
}

// DefaultAuthorize applies Outline's document policies. Like
// Document.findByPk in the Node server, it refuses deleted documents.
func DefaultAuthorize(app core.App, user, doc *core.Record) (Access, error) {
	if !doc.GetDateTime("deletedAt").IsZero() {
		return Access{}, nil
	}
	read, err := policy.CanReadDocument(app, user, doc)
	if err != nil || !read {
		return Access{}, err
	}
	update, err := policy.CanUpdateDocument(app, user, doc)
	if err != nil {
		return Access{}, err
	}
	return Access{Read: true, Update: update}, nil
}

// Register adds the internal routes and the /collaboration proxy to app.
func Register(app core.App, cfg Config) {
	if cfg.SidecarURL == "" {
		cfg.SidecarURL = DefaultSidecarURL
	}
	if cfg.Authorize == nil {
		cfg.Authorize = DefaultAuthorize
	}
	if cfg.Publisher == nil {
		cfg.Publisher = discard{}
	}
	h := &handlers{cfg: cfg}

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if cfg.Secret == "" {
			se.App.Logger().Warn("SIDECAR_SECRET is not set: collaborative editing is unavailable")
		}
		proxy, err := newProxy(cfg.SidecarURL)
		if err != nil {
			return err
		}
		se.Router.Any("/collaboration/{path...}", proxy)

		g := se.Router.Group("/internal")
		g.Bind(requireSecret(cfg.Secret))
		g.POST("/collaboration.authenticate", h.authenticate)
		g.POST("/collaboration.load", h.load)
		g.POST("/collaboration.initialize", h.initialize)
		g.POST("/collaboration.store", h.store)
		g.POST("/collaboration.view", h.view)
		return se.Next()
	})
}

// requireSecret lets through requests that carry the shared secret as a
// bearer token.
func requireSecret(secret string) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineRequireSidecarSecret",
		Func: func(e *core.RequestEvent) error {
			header := e.Request.Header.Get("Authorization")
			token, ok := strings.CutPrefix(header, "Bearer ")
			if secret == "" || !ok || subtle.ConstantTimeCompare([]byte(token), []byte(secret)) != 1 {
				return fail(e, http.StatusUnauthorized, "authentication_required", "Invalid sidecar secret")
			}
			return e.Next()
		},
	}
}

// fail answers in the error shape the sidecar reads: {error, message}.
func fail(e *core.RequestEvent, status int, id, message string) error {
	return e.JSON(status, map[string]any{"error": id, "message": message})
}
