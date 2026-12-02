package notifications

import (
	"context"
	"fmt"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Tasks runs the processors and tasks in tests, scheduling on jobs and
// publishing to pub.
type Tasks = tasks

// NewTasks returns the processors and tasks, scheduling on jobs and
// publishing to pub.
func NewTasks(jobs service.Enqueuer, pub events.Publisher) *Tasks {
	return &tasks{jobs: jobs, pub: pub}
}

// Run performs the processor or task called name with the event.
func (t *tasks) Run(ctx context.Context, app core.App, name string, ev events.Event) error {
	switch name {
	case notificationsProcessor:
		return t.notifications(ctx, app, ev)
	case documentSubscriptionProcessor:
		return t.subscriptions(ctx, app, ev)
	}
	def, ok := t.all()[name]
	if !ok {
		return fmt.Errorf("no task %s", name)
	}
	return def.run(ctx, app, ev)
}
