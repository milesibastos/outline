// Package service holds what the ported API endpoint groups share: their
// dependencies on other parts of the app, and the per-request context
// (actor, audited writes, presenter).
package service

import (
	"context"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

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
	return d
}

type logJobs struct{ app core.App }

func (l logJobs) Enqueue(_ core.App, task string, props any) error {
	l.app.Logger().Warn("No job queue: task not scheduled", "task", task, "props", props)
	return nil
}

type logEvents struct{ app core.App }

func (l logEvents) Publish(_ context.Context, e events.Event) {
	l.app.Logger().Debug("Event", "name", e.Name, "modelId", e.ModelID)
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
		UserID: user.Id, TeamID: team.Id, AuthType: authType(e), IP: e.RealIP(),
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

// authType is "api" for bearer tokens and "app" for the session cookie.
func authType(e *core.RequestEvent) string {
	if e.Request.Header.Get("Authorization") != "" {
		return "api"
	}
	return "app"
}

// Audited returns the request context with writes audited under the event
// name (the record's collection is prefixed, or opts.Namespace when set).
func (r *Request) Audited(opts reqctx.EventOptions) context.Context {
	return reqctx.WithEvent(r.Ctx, opts)
}
