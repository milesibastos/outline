// Package cleanup ports the cron tasks that only prune old rows:
// CleanupOldEventsTask, CleanupOldSearchQueriesTask and
// CleanupOAuthAuthorizationCodeTask.
package cleanup

import (
	"context"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

const (
	// retention is how long events and search queries are kept.
	retention = 365 * 24 * time.Hour
	// maxPerRun caps the rows one run deletes, as the Node tasks do.
	maxPerRun = 100_000
	// batchSize is how many rows one statement deletes, so each holds the
	// write lock briefly.
	batchSize = 1000
)

// cronOptions are the Node tasks' options: one attempt, background priority.
var cronOptions = jobs.TaskOptions{MaxAttempts: 1, Priority: jobs.PriorityBackground}

// Register registers the cleanup cron tasks on q.
func Register(q *jobs.Queue) {
	q.Cron("CleanupOldEventsTask", jobs.Hourly, 0, cronOptions, func(ctx context.Context, app core.App, _ jobs.CronProps) error {
		return logDeleted(app, "events", func() (int64, error) {
			return DeleteOlderThan(ctx, app, "events", "createdAt", time.Now().Add(-retention), maxPerRun)
		})
	})
	q.Cron("CleanupOldSearchQueriesTask", jobs.Hourly, 0, cronOptions, func(ctx context.Context, app core.App, _ jobs.CronProps) error {
		return logDeleted(app, "search_queries", func() (int64, error) {
			return DeleteOlderThan(ctx, app, "search_queries", "createdAt", time.Now().Add(-retention), maxPerRun)
		})
	})
	q.Cron("CleanupOAuthAuthorizationCodeTask", jobs.Daily, 0, cronOptions, func(ctx context.Context, app core.App, _ jobs.CronProps) error {
		return logDeleted(app, "oauth_authorization_codes", func() (int64, error) {
			return DeleteOlderThan(ctx, app, "oauth_authorization_codes", "expiresAt", time.Now().AddDate(0, -1, 0), 0)
		})
	})
}

func logDeleted(app core.App, table string, run func() (int64, error)) error {
	n, err := run()
	if n > 0 {
		app.Logger().Info("Deleted old rows", "table", table, "deleted", n)
	}
	return err
}

// DeleteOlderThan deletes up to limit rows of table (no limit when 0) whose
// date column is set and before cutoff, oldest first, in batches, and
// returns how many it deleted. It deletes with SQL, so record hooks do not
// run: use it only for tables without any.
func DeleteOlderThan(ctx context.Context, app core.App, table, column string, cutoff time.Time, limit int64) (int64, error) {
	before, err := types.ParseDateTime(cutoff)
	if err != nil {
		return 0, err
	}
	var total int64
	for limit == 0 || total < limit {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		batch := int64(batchSize)
		if limit > 0 {
			batch = min(batch, limit-total)
		}
		res, err := app.NonconcurrentDB().NewQuery(
			"DELETE FROM {{" + table + "}} WHERE [[id]] IN (SELECT [[id]] FROM {{" + table + "}} " +
				"WHERE [[" + column + "]] != '' AND [[" + column + "]] < {:cutoff} ORDER BY [[" + column + "]] LIMIT {:batch})",
		).Bind(dbx.Params{"cutoff": before.String(), "batch": batch}).Execute()
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < batch {
			break
		}
	}
	return total, nil
}
