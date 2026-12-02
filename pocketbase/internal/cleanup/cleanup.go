// Package cleanup ports the cron tasks that only prune old rows:
// CleanupOldEventsTask, CleanupOldSearchQueriesTask,
// CleanupOAuthAuthorizationCodeTask and CleanupWebhookDeliveriesTask.
package cleanup

import (
	"context"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// batchSize is how many rows one statement deletes, so each holds the write
// lock briefly.
const batchSize = 1000

// task is a cron task that deletes the rows of table whose column is older
// than its cutoff, at most limit per run (0 for no limit).
type task struct {
	name   string
	every  jobs.Interval
	limit  int
	table  string
	column string
	cutoff func(now types.DateTime) types.DateTime
}

var tasks = []task{
	// Events and search queries are kept for a year, 100,000 per run.
	{"CleanupOldEventsTask", jobs.Hourly, 100_000, "events", "createdAt", yearAgo},
	{"CleanupOldSearchQueriesTask", jobs.Hourly, 100_000, "search_queries", "createdAt", yearAgo},
	// OAuth authorization codes, a month after they expire.
	{"CleanupOAuthAuthorizationCodeTask", jobs.Daily, 0, "oauth_authorization_codes", "expiresAt",
		func(now types.DateTime) types.DateTime { return now.AddDate(0, -1, 0) }},

	// Webhook deliveries, a week after they were made.
	{"CleanupWebhookDeliveriesTask", jobs.Daily, 0, "webhook_deliveries", "createdAt",
		func(now types.DateTime) types.DateTime { return now.AddDate(0, 0, -7) }},
}

func yearAgo(now types.DateTime) types.DateTime { return now.AddDate(-1, 0, 0) }

// Register registers the cleanup cron tasks on q.
func Register(q *jobs.Queue) {
	for _, t := range tasks {
		q.Cron(t.name, t.every, t.limit, func(ctx context.Context, app core.App, props jobs.CronProps) error {
			limit := 0
			if t.limit > 0 {
				limit = props.Limit
			}
			n, err := DeleteOlderThan(ctx, app, t.table, t.column, t.cutoff(types.NowDateTime()), limit)
			if n > 0 {
				app.Logger().Info("Deleted old rows", "table", t.table, "deleted", n)
			}
			return err
		})
	}
}

// DeleteOlderThan deletes up to limit rows of table (no limit when 0) whose
// date column is set and before cutoff, oldest first, in batches, and
// returns how many it deleted. It deletes with SQL, so record hooks do not
// run: use it only for tables without any.
func DeleteOlderThan(ctx context.Context, app core.App, table, column string, cutoff types.DateTime, limit int) (int, error) {
	// Without a limit every match goes, so skip sorting, which needs an
	// index on column to be cheap.
	order := ""
	if limit > 0 {
		order = " ORDER BY [[" + column + "]]"
	}
	total := 0
	for limit == 0 || total < limit {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		batch := batchSize
		if limit > 0 {
			batch = min(batch, limit-total)
		}
		res, err := app.NonconcurrentDB().NewQuery(
			"DELETE FROM {{" + table + "}} WHERE [[id]] IN (SELECT [[id]] FROM {{" + table + "}} " +
				"WHERE [[" + column + "]] != '' AND [[" + column + "]] < {:cutoff}" + order + " LIMIT {:batch})",
		).Bind(dbx.Params{"cutoff": cutoff, "batch": batch}).Execute()
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += int(n)
		if int(n) < batch {
			break
		}
	}
	return total, nil
}
