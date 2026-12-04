package webhooks

import (
	"context"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Deliverer exposes WebhookProcessor and DeliverWebhookTask to the tests.
type Deliverer struct{ d *deliverer }

// NewDeliverer registers the tasks on q, as RegisterTasks.
func NewDeliverer(q *jobs.Queue, deps service.Deps, cfg DeliveryConfig) Deliverer {
	return Deliverer{newDeliverer(q, deps, cfg)}
}

// Process is WebhookProcessor.perform.
func (d Deliverer) Process(app core.App, ev events.Event) error {
	return d.d.process(context.Background(), app, ev)
}

// Perform is DeliverWebhookTask.perform.
func (d Deliverer) Perform(app core.App, subscriptionID string, ev events.Event) error {
	return d.PerformContext(context.Background(), app, subscriptionID, ev)
}

// PerformContext is Perform with the job's context.
func (d Deliverer) PerformContext(ctx context.Context, app core.App, subscriptionID string, ev events.Event) error {
	return d.d.perform(ctx, app, deliverProps{SubscriptionID: subscriptionID, Event: ev})
}

// ShouldQueue is WebhookProcessor.shouldQueue.
var ShouldQueue = shouldQueue
