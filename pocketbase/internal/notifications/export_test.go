package notifications

import (
	"context"
	"fmt"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
)

// Tasks runs the processors and tasks in tests, scheduling on jobs and
// publishing to pub.
type Tasks = tasks

// NewTasks returns the processors and tasks, scheduling on jobs and
// publishing to pub, with the content stub.
func NewTasks(jobs queue, pub events.Publisher) *Tasks {
	return &tasks{jobs: jobs, pub: pub, content: &content.Stub{}}
}

// WithAuth makes the tasks build team URLs with cfg.
func (t *tasks) WithAuth(cfg auth.Config) *Tasks {
	t.auth = cfg
	return t
}

// WithContent makes the tasks convert content with conv.
func (t *tasks) WithContent(conv content.Converter) *Tasks {
	t.content = conv
	return t
}

// Run performs the processor or task called name with the event.
func (t *tasks) Run(ctx context.Context, app core.App, name string, ev events.Event) error {
	switch name {
	case notificationsProcessor:
		return t.notifications(ctx, app, ev)
	case documentSubscriptionProcessor:
		return t.subscriptions(ctx, app, ev)
	case notificationsRevokeProcessor:
		return t.revoke(ctx, app, ev)
	case emailsProcessor:
		return t.emails(ctx, app, ev)
	}
	def, ok := t.all()[name]
	if !ok {
		return fmt.Errorf("no task %s", name)
	}
	return def.run(ctx, app, ev)
}

// RevokeScope is RevokeUserNotificationsTask's payload.
type RevokeScope = revokeScope

// Revoke performs RevokeUserNotificationsTask.
func (t *tasks) Revoke(ctx context.Context, app core.App, s RevokeScope) error {
	return t.revokeUserNotifications(ctx, app, s)
}
