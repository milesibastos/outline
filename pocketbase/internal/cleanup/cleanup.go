// Package cleanup ports Outline's housekeeping cron tasks (server/queues/tasks
// and plugins/webhooks/server/tasks) and the background tasks they schedule:
//
//   - pruning old rows: CleanupOldEventsTask, CleanupOldSearchQueriesTask,
//     CleanupOAuthAuthorizationCodeTask, CleanupOldNotificationsTask,
//     CleanupWebhookDeliveriesTask, CleanupDocumentInsightsTask and
//     CleanupOldImportsTask;
//   - expiring or failing stuck work: CleanupExpiredFileOperationsTask,
//     ErrorTimedOutFileOperationsTask and ErrorTimedOutImportsTask;
//   - CleanupDeletedDocumentsTask, CleanupDynamicOAuthClientsTask and
//     CleanupDemotedUserTask;
//   - CleanupDeletedTeamsTask with CleanupDeletedTeamTask, which permanently
//     delete teams 30 days after they were deleted (teamPermanentDeleter);
//   - document insights: RollupDocumentInsightsTask,
//     RollupWeeklyDocumentInsightsTask and UpdateDocumentsPopularityScoreTask;
//   - InviteReminderTask, which emails invited users who have not signed in
//     after two days.
//
// Outline splits some of these runs into partitions spread over a window so
// that several workers share them. One process owns the SQLite database here,
// so each run does its whole share at once.
package cleanup

import (
	"context"
	"maps"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// batchSize is how many rows one statement deletes, so each holds the write
// lock briefly.
const batchSize = 1000

// prune deletes the rows of table whose column is set and older than the
// cutoff, and that match where (an SQL condition, or empty).
type prune struct {
	table  string
	column string
	where  string
	cutoff func(now time.Time) time.Time
}

// pruneTask is a cron task that runs its prunes in order, each deleting at
// most limit rows per run (no limit when 0).
type pruneTask struct {
	name   string
	every  jobs.Interval
	limit  int
	prunes []prune
}

var pruneTasks = []pruneTask{
	// Events and search queries are kept for a year, 100,000 per run.
	{"CleanupOldEventsTask", jobs.Hourly, 100_000, []prune{{table: "events", column: "createdAt", cutoff: ago(-1, 0, 0)}}},
	{"CleanupOldSearchQueriesTask", jobs.Hourly, 100_000, []prune{{table: "search_queries", column: "createdAt", cutoff: ago(-1, 0, 0)}}},

	// OAuth authorization codes, a month after they expire.
	{"CleanupOAuthAuthorizationCodeTask", jobs.Daily, 0, []prune{{table: "oauth_authorization_codes", column: "expiresAt", cutoff: ago(0, -1, 0)}}},

	// Notifications after a year, or six months once viewed.
	{"CleanupOldNotificationsTask", jobs.Hourly, 0, []prune{
		{table: "notifications", column: "createdAt", cutoff: ago(-1, 0, 0)},
		{table: "notifications", column: "createdAt", where: "[[viewedAt]] != ''", cutoff: ago(0, -6, 0)},
	}},

	// Webhook deliveries after a week.
	{"CleanupWebhookDeliveriesTask", jobs.Daily, 0, []prune{{table: "webhook_deliveries", column: "createdAt", cutoff: ago(0, 0, -7)}}},

	// Daily and weekly document insights after 365 days, counted from the
	// start of today in UTC as `date` is a UTC day.
	{"CleanupDocumentInsightsTask", jobs.Daily, 0, []prune{{table: "document_insights", column: "date", cutoff: func(now time.Time) time.Time {
		return utcDay(now).AddDate(0, 0, -365)
	}}}},
}

// ago returns a cutoff that moves now by the given years, months and days.
func ago(years, months, days int) func(time.Time) time.Time {
	return func(now time.Time) time.Time { return now.AddDate(years, months, days) }
}

// dateTime converts t for comparison with PocketBase date fields.
func dateTime(t time.Time) string {
	d, _ := types.ParseDateTime(t)
	return d.String()
}

// utcDay is the start of t's day in UTC.
func utcDay(t time.Time) time.Time {
	return t.UTC().Truncate(24 * time.Hour)
}

// sqlLimit converts a task's limit for a LIMIT clause: no limit when 0 or
// less, as the prune tasks treat it.
func sqlLimit(limit int) int64 {
	if limit <= 0 {
		return -1
	}
	return int64(limit)
}

// cronTask is a cron task that reports how many items it handled.
type cronTask struct {
	name  string
	every jobs.Interval
	// msg is logged with the count when it is positive.
	msg string
	run func(ctx context.Context, app core.App, now time.Time, limit int) (int, error)
}

// Config is what the cleanup tasks need from the rest of the server.
type Config struct {
	// Storage holds the files that expired file operations and deleted OAuth
	// clients leave behind.
	Storage *files.Storage
	// Auth builds the workspace URLs of invite reminders.
	Auth auth.Config
	// Popularity tunes UpdateDocumentsPopularityScoreTask.
	Popularity PopularityConfig
}

// Register registers the cleanup tasks on q.
func Register(q *jobs.Queue, cfg Config) {
	storage, popularity := cfg.Storage, cfg.Popularity
	for _, t := range pruneTasks {
		q.Cron(t.name, t.every, t.limit, func(ctx context.Context, app core.App, props jobs.CronProps) error {
			limit := 0
			if t.limit > 0 {
				limit = props.Limit
			}
			return t.run(ctx, app, time.Now(), limit)
		})
	}

	tasks := []cronTask{
		{"CleanupOldImportsTask", jobs.Daily, "Deleted old import tasks",
			func(ctx context.Context, app core.App, now time.Time, _ int) (int, error) {
				return DeleteOldImportTasks(ctx, app, now)
			}},
		{"ErrorTimedOutImportsTask", jobs.Hourly, "Errored timed out imports",
			func(_ context.Context, app core.App, now time.Time, limit int) (int, error) {
				return ErrorTimedOutImports(app, now, limit)
			}},
		{"ErrorTimedOutFileOperationsTask", jobs.Hourly, "Errored timed out file operations",
			func(_ context.Context, app core.App, now time.Time, limit int) (int, error) {
				return ErrorTimedOutFileOperations(app, now, limit)
			}},
		{"CleanupExpiredFileOperationsTask", jobs.Hourly, "Expired file operations",
			func(ctx context.Context, app core.App, now time.Time, limit int) (int, error) {
				return ExpireFileOperations(ctx, app, storage, now, limit)
			}},
		{"CleanupDeletedDocumentsTask", jobs.Hourly, "Destroyed deleted documents",
			func(ctx context.Context, app core.App, now time.Time, limit int) (int, error) {
				return DeleteTrashedDocuments(ctx, app, q, now, limit)
			}},
		{"CleanupDynamicOAuthClientsTask", jobs.Daily, "Deleted dynamic OAuth clients",
			func(ctx context.Context, app core.App, now time.Time, limit int) (int, error) {
				return DeleteDynamicOAuthClients(ctx, app, storage, now, limit)
			}},
		{"RollupDocumentInsightsTask", jobs.Daily, "Rolled up document insights", RollupDocumentInsights},
		{"RollupWeeklyDocumentInsightsTask", jobs.Daily, "Rolled up weeks of document insights", RollupWeeklyDocumentInsights},
		{"InviteReminderTask", jobs.Daily, "Sent invite reminders",
			func(ctx context.Context, app core.App, now time.Time, _ int) (int, error) {
				return SendInviteReminders(ctx, app, cfg.Auth, now)
			}},
	}
	for _, t := range tasks {
		q.Cron(t.name, t.every, 0, func(ctx context.Context, app core.App, props jobs.CronProps) error {
			n, err := t.run(ctx, app, time.Now(), props.Limit)
			if n > 0 {
				app.Logger().Info(t.msg, "count", n)
			}
			return err
		})
	}

	registerTeams(q)
	q.Cron("UpdateDocumentsPopularityScoreTask", jobs.Hourly, 0, func(ctx context.Context, app core.App, props jobs.CronProps) error {
		now := time.Now()
		if !popularity.due(props.ScheduledAt, now) {
			return nil
		}
		n, err := UpdatePopularityScores(ctx, app, popularity, now)
		if n > 0 {
			app.Logger().Info("Updated document popularity scores", "count", n)
		}
		return err
	})
	jobs.Define(q, CleanupDemotedUserTask, jobs.TaskOptions{Priority: jobs.PriorityBackground},
		func(ctx context.Context, app core.App, props CleanupDemotedUserProps) error {
			return CleanupDemotedUser(ctx, app, props.UserID)
		})
}

// run runs the task's prunes, each deleting at most limit rows (no limit
// when 0).
func (t pruneTask) run(ctx context.Context, app core.App, now time.Time, limit int) error {
	for _, p := range t.prunes {
		n, err := deleteOlderThan(ctx, app, p, dateTime(p.cutoff(now)), limit)
		if n > 0 {
			app.Logger().Info("Deleted old rows", "table", p.table, "deleted", n)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// deleteOlderThan deletes up to limit rows (no limit when 0) that p selects
// with cutoff, oldest first, and returns how many it deleted.
func deleteOlderThan(ctx context.Context, app core.App, p prune, cutoff string, limit int) (int, error) {
	where := "[[" + p.column + "]] != '' AND [[" + p.column + "]] < {:cutoff}"
	if p.where != "" {
		where += " AND (" + p.where + ")"
	}

	// Without a limit every match goes, so skip sorting, which needs an index
	// on column to be cheap.
	if limit > 0 {
		where += " ORDER BY [[" + p.column + "]]"
	}
	return deleteInBatches(ctx, app, p.table, where, dbx.Params{"cutoff": cutoff}, limit)
}

// deleteInBatches deletes up to limit rows of table (no limit when 0) that
// match where (an SQL condition, optionally followed by an ORDER BY), in
// batches of batchSize, and returns how many it deleted. It deletes with
// SQL, so record hooks and cascades do not run: use it only for rows that
// have none.
func deleteInBatches(ctx context.Context, app core.App, table, where string, params dbx.Params, limit int) (int, error) {
	total := 0
	for limit == 0 || total < limit {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		batch := batchSize
		if limit > 0 {
			batch = min(batch, limit-total)
		}
		p := dbx.Params{"batch": batch}
		maps.Copy(p, params)
		res, err := app.NonconcurrentDB().NewQuery(
			"DELETE FROM {{" + table + "}} WHERE [[id]] IN (SELECT [[id]] FROM {{" + table + "}} WHERE " + where + " LIMIT {:batch})",
		).Bind(p).Execute()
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
