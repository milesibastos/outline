package notifications

import (
	"context"
	"fmt"
	"maps"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Tasks runs the processors and tasks in tests, scheduling on jobs and
// publishing to pub.
type Tasks struct{ t *tasks }

func NewTasks(jobs service.Enqueuer, pub events.Publisher) Tasks {
	return Tasks{&tasks{jobs: jobs, pub: pub}}
}

// Run performs the processor or task called name with the event.
func (x Tasks) Run(ctx context.Context, app core.App, name string, ev events.Event) error {
	all := maps.Clone(x.t.notificationTasks())
	maps.Copy(all, x.t.subscriptionTasks())
	all[notificationsProcessor] = x.t.notifications
	all[documentSubscriptionProcessor] = x.t.subscriptions
	fn, ok := all[name]
	if !ok {
		return fmt.Errorf("no task %s", name)
	}
	return fn(ctx, app, ev)
}
