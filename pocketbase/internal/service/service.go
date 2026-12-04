// Package service holds what the ported API endpoint groups share: their
// dependencies on other parts of the app, and the per-request context
// (actor, audited writes, presenter).
package service

import (
	"context"
	"math"
	"net/http"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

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

	// SecretKey checks CSRF tokens and the tokens of links in emails
	// (SECRET_KEY).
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

	// Page is the request's limit and offset on a route with Paginate.
	Page api.Pagination
}

// NewRequest builds the Request of a route behind auth.RequireUser or
// auth.OptionalUser. Without a signed-in user, Actor is nil.
func NewRequest(e *core.RequestEvent, d Deps) *Request {
	user, team := auth.CurrentUser(e)
	return NewRequestAs(e, d, user, team, auth.CurrentAuthType(e))
}

// NewRequestAs builds the Request of a route that finds its user by other
// means than a session, such as Slack's hooks, which name a Slack user.
// authType is recorded on audit events and search queries. A nil user
// makes an anonymous request: no Actor, and only the IP in its context.
func NewRequestAs(e *core.RequestEvent, d Deps, user, team *core.Record, authType string) *Request {
	r := &Request{
		E: e,
		Present: &present.Presenter{
			App:        e.App,
			Content:    d.Content,
			APIVersion: present.APIVersion(e.Request.Header.Get("x-api-version")),
		},
	}
	if user == nil {
		r.Ctx = reqctx.WithActor(e.Request.Context(), reqctx.Actor{IP: e.RealIP()})
		return r
	}
	r.Actor = policy.NewActor(user, team)
	r.Ctx = reqctx.WithActor(e.Request.Context(), reqctx.Actor{
		UserID: user.Id, TeamID: team.Id, AuthType: authType, IP: e.RealIP(),
	})
	r.Present.ViewerID = user.Id
	return r
}

// NewTaskRequest builds the Request of background work that changes data
// as user, like createContext({ user, ip }) in a task or processor, so that
// it can share the helpers of the API endpoints. Its event has no response,
// and its request carries ctx.
func NewTaskRequest(ctx context.Context, app core.App, d Deps, user, team *core.Record, ip string) *Request {
	e := &core.RequestEvent{App: app}
	e.Request, _ = http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	return &Request{
		E:     e,
		Actor: policy.NewActor(user, team),
		Ctx:   reqctx.WithActor(ctx, reqctx.Actor{UserID: user.Id, TeamID: team.Id, IP: ip}),
		Present: &present.Presenter{
			App:        app,
			Content:    d.Content,
			APIVersion: present.APIVersion(""),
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

// Limit is a route's rate limit: Requests per Window for each caller, as
// auth.RateLimitIdentifiers tells them apart (see api.RateLimit).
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

	// Paginate reads the limit and offset into Request.Page before the
	// handler validates the body, as the pagination() middleware does.
	Paginate bool

	// GET serves the route on GET too, with the body read from the query
	// string (router.register with ["get", "post"]).
	GET bool

	// BodyLimit, when set, replaces PocketBase's request body limit, for
	// routes that take uploads.
	BodyLimit int64

	// Timeout, when set, extends the connection's read and write deadlines
	// before the body is read, for routes that receive uploads or run longer
	// than PocketBase's five-minute server timeouts.
	Timeout time.Duration

	// AppOnly refuses API keys, as auth({ type: AuthenticationType.APP })
	// does on routes that only the web app may call, such as those that
	// change how people sign in or record a view.
	AppOnly bool

	// Optional also serves callers who are not signed in, as
	// auth({ optional: true }): the handler's Actor is nil for them, and
	// the rate limit counts them by IP.
	Optional bool
}

// Bind adds routes under /api with the Node server's middleware: the
// response envelope, the route's rate limit, a signed-in user and CSRF for
// cookie sessions.
//
// A route whose path PocketBase already serves (POST /api/batch, its record
// batch API) takes that path's requests in router middleware instead, since
// PocketBase's route cannot be removed. Only the paths in pocketBaseRoutes
// are taken over: any other path bound twice still panics when the router
// builds its mux.
func Bind(r *router.Router[*core.RequestEvent], d Deps, routes []Route) {
	envelope := api.Envelope()
	csrf := api.RequireCSRFToken(d.SecretKey, auth.SessionCookie)
	identify := auth.RateLimitIdentifiers(d.Auth)
	g := r.Group("/api").Bind(envelope)
	for _, rt := range routes {
		session := auth.RequireUser(d.Auth)
		if rt.Optional {
			session = auth.OptionalUser(d.Auth)
		}

		// The route's limit runs first, before the session and CSRF checks,
		// by its priority (see api.RateLimit).
		var middleware []*hook.Handler[*core.RequestEvent]
		if rt.Limit != nil {
			middleware = append(middleware, api.RateLimit(rt.Limit.Requests, rt.Limit.Window, identify))
		}
		middleware = append(middleware, session, csrf)
		if rt.AppOnly {
			middleware = append(middleware, auth.RequireAppSession())
		}
		if rt.BodyLimit > 0 {
			middleware = append(middleware, apis.BodyLimit(rt.BodyLimit))
		}
		if rt.Timeout > 0 {
			middleware = append(middleware, extendDeadlines(rt.Timeout))
		}
		action := func(e *core.RequestEvent) error {
			if rt.Role != "" {
				// An Optional route lets callers through who are not signed in.
				user, _ := auth.CurrentUser(e)
				if user == nil {
					return api.AuthenticationError("Authentication required")
				}
				if !policy.RoleAtLeast(user.GetString("role"), rt.Role) {
					return api.RoleRequiredError(rt.Role)
				}
			}
			b, err := api.ReadBody(e)
			if err != nil {
				return err
			}
			r := NewRequest(e, d)
			if rt.Paginate {
				if r.Page, err = api.Paginate(e, b); err != nil {
					return err
				}
			}
			return rt.Fn(r, b)
		}
		if rt.GET {
			g.GET("/"+rt.Name, action).Bind(middleware...)
		}
		path := "/api/" + rt.Name
		if !slices.Contains(pocketBaseRoutes, path) || !r.HasRoute(http.MethodPost, path) {
			g.POST("/"+rt.Name, action).Bind(middleware...)
			continue
		}

		// PocketBase's route drops the body limit, so add it back (a route's
		// own BodyLimit in middleware replaces it, as they share an id).
		chain := &hook.Hook[*core.RequestEvent]{}
		for _, h := range slices.Concat([]*hook.Handler[*core.RequestEvent]{apis.BodyLimit(apis.DefaultMaxBodySize)}, middleware) {
			chain.Bind(h)
		}
		matches := func(e *core.RequestEvent) bool {
			return e.Request.Method == http.MethodPost && e.Request.URL.Path == path
		}

		// The envelope keeps its own priority, outside PocketBase's panic
		// recovery and rate limit, so their errors are written in Outline's
		// format too, as for a route of its own.
		r.Bind(&hook.Handler[*core.RequestEvent]{
			Id:       "outlineRouteEnvelope:" + rt.Name,
			Priority: envelope.Priority,
			Func: func(e *core.RequestEvent) error {
				if matches(e) {
					return envelope.Func(e)
				}
				return e.Next()
			},
		})
		r.Bind(&hook.Handler[*core.RequestEvent]{
			Id: "outlineRoute:" + rt.Name,

			// After every other router middleware, as for a route of its own.
			Priority: math.MaxInt32,
			Func: func(e *core.RequestEvent) error {
				if matches(e) {
					return chain.Trigger(e, action)
				}
				return e.Next()
			},
		})
	}
}

// pocketBaseRoutes are the POST routes PocketBase serves itself that a
// ported route takes over (see Bind).
var pocketBaseRoutes = []string{"/api/batch"}

// extendDeadlines sets the connection's read and write deadlines to timeout
// from now. It runs before the session middleware, as the CSRF check may
// read a form body, and the read deadline also ends the request's context
// once the body is read. Not every ResponseWriter supports deadlines
// (httptest), so errors are ignored.
func extendDeadlines(timeout time.Duration) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id:       "outlineExtendDeadlines",
		Priority: apis.DefaultBodyLimitMiddlewarePriority + 1,
		Func: func(e *core.RequestEvent) error {
			rc := http.NewResponseController(e.Response)
			deadline := time.Now().Add(timeout)
			_ = rc.SetReadDeadline(deadline)
			_ = rc.SetWriteDeadline(deadline)
			return e.Next()
		},
	}
}

// ReplaceMarkdownImages copies the images of markdown that the request's
// actor sent to attachments of theirs, and points the Markdown at the
// copies (files.ReplaceMarkdownImages). The sidecar refusing to parse the
// Markdown is a validation error.
//
// discard deletes the copies: Node saves them in the request's
// transaction, so a request that fails before it saves the Markdown calls
// it, to leave none behind.
func (d Deps) ReplaceMarkdownImages(r *Request, markdown string, base64Only bool) (out string, discard func(), err error) {
	actor := files.ActorFor(r.Actor)
	out, ids, err := files.ReplaceMarkdownImages(r.Ctx, r.E.App, d.Files, d.Storage, d.Content, actor, markdown, base64Only)
	discard = func() { files.DeleteAttachments(r.E.App, actor.TeamID, ids) }
	if msg, ok := content.ValidationMessage(err); ok {
		return "", discard, api.ValidationError("%s", msg)
	}
	return out, discard, err
}
