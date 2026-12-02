// Package service holds what the ported API endpoint groups share: their
// dependencies on other parts of the app, and the per-request context
// (actor, audited writes, presenter).
package service

import (
	"context"
	"net/http"
	"time"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// Version is the Outline release this server ports (package.json's
// version). Builds can set it with -ldflags "-X .../internal/service.Version=…".
var Version = "1.13.0"

// Enqueuer schedules a background task, like Outline's BaseTask.schedule.
// task is the Node task class name (for example "ExportJSONTask") and props
// the JSON it is scheduled with. Pass the transaction's app, so the job is
// stored with the data and only runs if it commits. internal/jobs.Queue
// implements it.
type Enqueuer interface {
	Enqueue(app core.App, task string, props any) error
}

// Deps are the dependencies of the API endpoint groups.
type Deps struct {
	// Auth configures how the session is read.
	Auth auth.Config

	// SecretKey checks CSRF tokens (SECRET_KEY).
	SecretKey string

	// Content converts document content (the Node sidecar).
	Content content.Converter

	// Collab notifies the collaboration server of changes made by the API.
	Collab content.Collaboration

	// Jobs schedules background tasks.
	Jobs Enqueuer

	// Events receives audit events after commit.
	Events events.Publisher

	// Files configures file storage and signed URLs (the environment by
	// default), and Storage holds the files.
	Files   *files.Config
	Storage *files.Storage
}

// WithDefaults fills in missing dependencies: the sidecar from the
// environment, and a job queue and event publisher that only log.
func (d Deps) WithDefaults(app core.App) Deps {
	if d.Content == nil || d.Collab == nil {
		s := content.SidecarFromEnv()
		if d.Content == nil {
			d.Content = s
		}
		if d.Collab == nil {
			d.Collab = s
		}
	}
	if d.Jobs == nil {
		d.Jobs = logJobs{app}
	}
	if d.Events == nil {
		d.Events = logEvents{app}
	}
	if d.Files == nil {
		cfg := files.ConfigFromEnv()
		d.Files = &cfg
	} else {
		// A copy, so the caller's configuration is left as it is.
		cfg := *d.Files
		cfg.WithDefaults()
		d.Files = &cfg
	}
	if d.Storage == nil {
		d.Storage = files.NewStorage(app, d.Files.KeyPrefix)
	}
	return d
}

// Disconnect closes the collaboration connections of users whose access
// may have shrunk, after the change committed
// (CollaborationAuthorizationProcessor). Failures are logged.
func (d Deps) Disconnect(r *Request, userIDs []string) {
	if len(userIDs) == 0 {
		return
	}
	if err := d.Collab.Disconnect(r.Ctx, content.DisconnectTarget{UserIDs: userIDs}); err != nil {
		r.E.App.Logger().Warn("Failed to disconnect collaboration", "userIds", userIDs, "error", err)
	}
}

type logJobs struct{ app core.App }

func (l logJobs) Enqueue(_ core.App, task string, props any) error {
	l.app.Logger().Warn("No job queue: task not scheduled", "task", task, "props", props)
	return nil
}

type logEvents struct{ app core.App }

func (l logEvents) Publish(_ core.App, e events.Event) error {
	l.app.Logger().Debug("Event", "name", e.Name, "modelId", e.ModelID)
	return nil
}

// Request is what a handler knows about the request it serves.
type Request struct {
	E     *core.RequestEvent
	Actor *policy.Actor

	// Ctx carries the actor, so record hooks write audit events for it.
	Ctx context.Context

	// Present renders responses for the actor.
	Present *present.Presenter
}

// NewRequest builds the Request of a route behind auth.RequireUser.
func NewRequest(e *core.RequestEvent, d Deps) *Request {
	user, team := auth.CurrentUser(e)
	actor := policy.NewActor(user, team)
	ctx := reqctx.WithActor(e.Request.Context(), reqctx.Actor{
		UserID: user.Id, TeamID: team.Id, AuthType: auth.CurrentAuthType(e), IP: e.RealIP(),
	})
	return &Request{
		E:     e,
		Actor: actor,
		Ctx:   ctx,
		Present: &present.Presenter{
			App:        e.App,
			Content:    d.Content,
			APIVersion: present.APIVersion(e.Request.Header.Get("x-api-version")),
			ViewerID:   user.Id,
		},
	}
}

// Audited returns the request context with writes audited under the event
// name (the record's collection is prefixed, or opts.Namespace when set).
func (r *Request) Audited(opts reqctx.EventOptions) context.Context {
	return reqctx.WithEvent(r.Ctx, opts)
}

// Handler serves one endpoint with the request body read.
type Handler func(r *Request, b api.Body) error

// Limit is a per-user rate limit: Requests per Window.
type Limit struct {
	Requests int
	Window   time.Duration
}

// Route is one endpoint of a group, such as "collections.create".
type Route struct {
	Name  string
	Fn    Handler
	Limit *Limit

	// Role is the lowest role allowed, as auth({ role }) (member lets
	// admins and members in).
	Role string

	// GET serves the route on GET too, with the body read from the query
	// string (router.register with ["get", "post"]).
	GET bool

	// BodyLimit, when set, replaces PocketBase's request body limit, for
	// routes that take uploads.
	BodyLimit int64
}

// Bind adds routes under /api with the Node server's middleware: the
// response envelope, a signed-in user, CSRF for cookie sessions and the
// route's rate limit per user.
func Bind(r *router.Router[*core.RequestEvent], d Deps, routes []Route) {
	g := r.Group("/api").Bind(
		api.Envelope(),
		auth.RequireUser(d.Auth),
		api.RequireCSRFToken(d.SecretKey, auth.SessionCookie),
	)
	for _, rt := range routes {
		handle := func(e *core.RequestEvent) error {
			if rt.Role != "" {
				if user, _ := auth.CurrentUser(e); !policy.RoleAtLeast(user.GetString("role"), rt.Role) {
					return api.RoleRequiredError(rt.Role)
				}
			}
			b, err := api.ReadBody(e)
			if err != nil {
				return err
			}
			return rt.Fn(NewRequest(e, d), b)
		}
		methods := []string{http.MethodPost}
		if rt.GET {
			methods = append(methods, http.MethodGet)
		}

		// One limiter per route, so that its methods share the count, as the
		// Node server's limiters are per path.
		var limit *hook.Handler[*core.RequestEvent]
		if rt.Limit != nil {
			limit = api.RateLimit(rt.Limit.Requests, rt.Limit.Window, perUser)
		}
		for _, method := range methods {
			route := g.Route(method, "/"+rt.Name, handle)
			if limit != nil {
				route.Bind(limit)
			}
			if rt.BodyLimit > 0 {
				route.Bind(apis.BodyLimit(rt.BodyLimit))
			}
		}
	}
}

func perUser(e *core.RequestEvent) string {
	user, _ := auth.CurrentUser(e)
	return "user:" + user.Id
}
