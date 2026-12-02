package webhooks

import (
	"context"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// deliveryRetention is how long deliveries are kept, for the settings page's
// delivery log.
const deliveryRetentionDays = 7

// RegisterTasks registers the plugin's background tasks on q.
func RegisterTasks(q *jobs.Queue) {
	// CleanupWebhookDeliveriesTask: deliveries older than a week, daily.
	q.Cron("CleanupWebhookDeliveriesTask", jobs.Daily, 0, func(ctx context.Context, app core.App, _ jobs.CronProps) error {
		return cleanupDeliveries(ctx, app)
	})
}

func cleanupDeliveries(ctx context.Context, app core.App) error {
	cutoff := types.NowDateTime().AddDate(0, 0, -deliveryRetentionDays)
	n, err := cleanup.DeleteOlderThan(ctx, app, Deliveries, "createdAt", cutoff, 0)
	if n > 0 {
		app.Logger().Info("Deleted old webhook deliveries", "deleted", n)
	}
	return err
}
