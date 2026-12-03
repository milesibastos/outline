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
//	POST /internal/collaboration.sessions      documents with open connections
//	POST /internal/collaboration.scope         narrows an access change
//
// The web app keeps connecting to /collaboration/<room> on Outline's own
// origin, which is proxied to the sidecar.
//
// Permissions are Outline's document policies (internal/policy), through
// Config.Authorize.
package collab

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Access is what a user may do with a document.
type Access struct {
	Read   bool
	Update bool
}

// Authorizer decides what user, of the workspace team, may do with doc. doc
// is a record of documents, deleted or not.
type Authorizer func(app core.App, user, team, doc *core.Record) (Access, error)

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
	// Collaboration closes connections whose access changed. Nil means the
	// sidecar at SidecarURL, when Secret is set.
	Collaboration content.Collaboration
}

// ConfigFromEnv reads Config from the environment, with the sidecar address
// and secret the content client uses.
func ConfigFromEnv(authCfg auth.Config) Config {
	sidecar := content.SidecarFromEnv()
	return Config{Secret: sidecar.Secret, SidecarURL: sidecar.URL, Auth: authCfg}
}

// DefaultAuthorize applies Outline's document policies. Like
// Document.findByPk in the Node server, it refuses deleted documents.
func DefaultAuthorize(app core.App, user, team, doc *core.Record) (Access, error) {
	if !doc.GetDateTime("deletedAt").IsZero() {
		return Access{}, nil
	}
	actor := policy.NewActor(user, team)
	d, err := policy.LoadDocument(app, actor, doc)
	if err != nil {
		return Access{}, err
	}
	return Access{
		Read:   policy.CanDocument(actor, "read", d),
		Update: policy.CanDocument(actor, "update", d),
	}, nil
}

// Register adds the internal routes and the /collaboration proxy to app.
func Register(app core.App, cfg Config) {
	if cfg.SidecarURL == "" {
		cfg.SidecarURL = content.SidecarFromEnv().URL
	}
	if cfg.Authorize == nil {
		cfg.Authorize = DefaultAuthorize
	}
	if cfg.Publisher == nil {
		cfg.Publisher = discard{}
	}
	if cfg.Collaboration == nil && cfg.Secret != "" {
		cfg.Collaboration = content.NewSidecar(cfg.SidecarURL, cfg.Secret)
	}
	h := &handlers{cfg: cfg}

	// Rotating an account's tokenKey revokes its tokens, as signing out does.
	// Open connections were authorized with them, so they are closed and
	// their clients must authenticate again, like users.signout in Node.
	app.OnRecordUpdate(auth.AccountsCollection).BindFunc(func(e *core.RecordEvent) error {
		revoked := e.Record.TokenKey() != e.Record.Original().TokenKey()
		if err := e.Next(); err != nil || !revoked || cfg.Collaboration == nil {
			return err
		}
		app, accountID := e.App, e.Record.Id
		afterCommit(app, func() { go disconnectAccount(app, cfg.Collaboration, accountID) })
		return nil
	})

	// Ahead of the other serve hooks: the job queue starts in one, and jobs
	// that fell due while the server was down must not flatten state before
	// the sidecar reported the rooms it has open.
	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{
		Id:       "outlineCollaborationServing",
		Priority: -1,
		Func: func(se *core.ServeEvent) error {
			sessionsOf(se.App).serving(time.Now())
			return se.Next()
		},
	})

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
		g.POST("/collaboration.sessions", h.recordSessions)
		g.POST("/collaboration.scope", h.scope)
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

// disconnectAccount closes the collaboration connections of every workspace
// user of an account.
func disconnectAccount(app core.App, collaboration content.Collaboration, accountID string) {
	var userIDs []string
	err := app.DB().Select("id").From("users").
		Where(dbx.HashExp{"accountId": accountID}).
		Column(&userIDs)
	if err == nil && len(userIDs) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err = collaboration.Disconnect(ctx, content.DisconnectTarget{UserIDs: userIDs})
	}
	if err != nil {
		app.Logger().Warn("Unable to close collaboration connections of revoked tokens",
			"accountId", accountID, "error", err.Error())
	}
}

// afterCommit runs fn once the transaction app is in commits, or at once when
// there is none.
func afterCommit(app core.App, fn func()) {
	if !app.IsTransactional() {
		fn()
		return
	}
	app.TxInfo().OnComplete(func(txErr error) error {
		if txErr == nil {
			fn()
		}
		return nil
	})
}
