// Package reqctx carries who is acting, and how their writes are audited,
// through a context.Context.
//
// Outline threads a Koa context through Sequelize hooks (toHookContext) so
// that model hooks know the actor, the IP and the event options. PocketBase
// gives every record hook the context of the app a record is saved or
// deleted with (app.WithContext(ctx).Save, read with e.App.Context()), so
// the same data rides on it here.
package reqctx

import "context"

// Actor is the authenticated user behind a request.
type Actor struct {
	UserID   string
	TeamID   string
	AuthType string // "app", "api", "oauth"
	IP       string
}

// EventOptions mirror Outline's EventOverrideOptions. Their presence on a
// context is what Outline's `*WithCtx` methods signal: only writes that carry
// them produce an audit event.
type EventOptions struct {
	// Name overrides the event name; the namespace is prefixed automatically.
	Name string

	// Namespace overrides the event namespace, which is the record's
	// collection by default. Memberships use it: their events belong to the
	// collection or document ("collections.add_user").
	Namespace string

	// Data is extra data stored and published with the event.
	Data map[string]any

	// UserID is the user the event is about; defaults to the record's userId.
	UserID string

	// SkipPersist publishes the event without writing it to the events
	// collection (Outline's `persist: false`).
	SkipPersist bool
}

// WithActor returns a context that carries the actor.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom returns the actor on the context, if any.
func ActorFrom(ctx context.Context) (Actor, bool) {
	a, ok := ctx.Value(actorKey{}).(Actor)
	return a, ok
}

// WithEvent returns a context whose writes are audited with the options.
// It replaces any options already on the context.
func WithEvent(ctx context.Context, opts EventOptions) context.Context {
	return context.WithValue(ctx, eventKey{}, &opts)
}

// WithoutEvent returns a context whose writes are not audited.
func WithoutEvent(ctx context.Context) context.Context {
	return context.WithValue(ctx, eventKey{}, (*EventOptions)(nil))
}

// EventFrom returns the event options on the context, if writes are audited.
func EventFrom(ctx context.Context) (EventOptions, bool) {
	opts, _ := ctx.Value(eventKey{}).(*EventOptions)
	if opts == nil {
		return EventOptions{}, false
	}
	return *opts, true
}

// EventDisabled reports whether WithoutEvent marked the context's writes as
// not audited, as opposed to the context carrying no choice at all.
func EventDisabled(ctx context.Context) bool {
	opts, ok := ctx.Value(eventKey{}).(*EventOptions)
	return ok && opts == nil
}

type actorKey struct{}

type eventKey struct{}
