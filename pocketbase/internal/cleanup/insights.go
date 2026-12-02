package cleanup

import (
	"context"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// Document insights are daily (and, after a month, weekly) counts of the
// views, comments, reactions and revisions of each document, rolled up from
// the events, comments, reactions and revisions tables
// (server/models/DocumentInsight.ts).

const (
	periodDay  = "day"
	periodWeek = "week"

	// recomputeDays is how many days before today RollupDocumentInsightsTask
	// recomputes on each run, so that late writes settle into the rollup.
	recomputeDays = 2

	// weeklyCutoffDays is how old daily rows must be before
	// RollupWeeklyDocumentInsightsTask collapses them into weekly ones.
	weeklyCutoffDays = 30
)

// day is the layout of document_insights.date as PocketBase stores it.
const dayLayout = "2006-01-02 15:04:05.000Z"

// newUUID is an SQL expression for a random (version 4) UUID, the id format
// of Outline's tables.
const newUUID = "lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' || substr(hex(randomblob(2)), 2) || '-' || " +
	"substr('89ab', 1 + (abs(random()) % 4), 1) || substr(hex(randomblob(2)), 2) || '-' || hex(randomblob(6)))"

// rollupSQL is DocumentInsight.rollupPeriod for SQLite: the activity of
// every document that is not deleted, between {:start} and {:end}, upserted
// as the {:period} row dated {:date}.
const rollupSQL = `
WITH live AS (
  SELECT [[id]], [[teamId]] FROM {{documents}} WHERE [[deletedAt]] = ''
),
view_counts AS (
  SELECT e.[[documentId]], COUNT(*) AS n, COUNT(DISTINCT e.[[userId]]) AS people
  FROM {{events}} e JOIN live ON live.[[id]] = e.[[documentId]]
  WHERE e.[[name]] = 'views.create' AND e.[[createdAt]] >= {:start} AND e.[[createdAt]] < {:end}
  GROUP BY e.[[documentId]]
),
comment_counts AS (
  SELECT c.[[documentId]], COUNT(*) AS n
  FROM {{comments}} c JOIN live ON live.[[id]] = c.[[documentId]]
  WHERE c.[[createdAt]] >= {:start} AND c.[[createdAt]] < {:end}
  GROUP BY c.[[documentId]]
),
reaction_counts AS (
  SELECT c.[[documentId]], COUNT(rx.[[id]]) AS n
  FROM {{reactions}} rx JOIN {{comments}} c ON c.[[id]] = rx.[[commentId]] JOIN live ON live.[[id]] = c.[[documentId]]
  WHERE rx.[[createdAt]] >= {:start} AND rx.[[createdAt]] < {:end}
  GROUP BY c.[[documentId]]
),
revision_counts AS (
  SELECT r.[[documentId]], COUNT(*) AS n, COUNT(DISTINCT r.[[userId]]) AS people
  FROM {{revisions}} r JOIN live ON live.[[id]] = r.[[documentId]]
  WHERE r.[[createdAt]] >= {:start} AND r.[[createdAt]] < {:end}
  GROUP BY r.[[documentId]]
),
active AS (
  SELECT [[documentId]] FROM view_counts
  UNION SELECT [[documentId]] FROM comment_counts
  UNION SELECT [[documentId]] FROM reaction_counts
  UNION SELECT [[documentId]] FROM revision_counts
)
INSERT INTO {{document_insights}} (
  [[id]], [[documentId]], [[teamId]], [[date]], [[period]],
  [[viewCount]], [[viewerCount]], [[commentCount]], [[reactionCount]], [[revisionCount]], [[editorCount]],
  [[createdAt]], [[updatedAt]]
)
SELECT ` + newUUID + `, live.[[id]], live.[[teamId]], {:date}, {:period},
  COALESCE(v.n, 0), COALESCE(v.people, 0), COALESCE(c.n, 0), COALESCE(rx.n, 0), COALESCE(r.n, 0), COALESCE(r.people, 0),
  {:now}, {:now}
FROM active a
JOIN live ON live.[[id]] = a.[[documentId]]
LEFT JOIN view_counts v ON v.[[documentId]] = live.[[id]]
LEFT JOIN comment_counts c ON c.[[documentId]] = live.[[id]]
LEFT JOIN reaction_counts rx ON rx.[[documentId]] = live.[[id]]
LEFT JOIN revision_counts r ON r.[[documentId]] = live.[[id]]
WHERE true
ON CONFLICT ([[documentId]], [[date]], [[period]]) DO UPDATE SET
  [[viewCount]] = excluded.[[viewCount]],
  [[viewerCount]] = excluded.[[viewerCount]],
  [[commentCount]] = excluded.[[commentCount]],
  [[reactionCount]] = excluded.[[reactionCount]],
  [[revisionCount]] = excluded.[[revisionCount]],
  [[editorCount]] = excluded.[[editorCount]],
  [[updatedAt]] = excluded.[[updatedAt]]`

// RollupPeriod is DocumentInsight.rollupPeriod: it counts each live
// document's activity in the days days from start (a UTC day), and upserts
// it as the document's insight of period dated start. Documents with no
// activity get no row. It returns how many rows it wrote.
func RollupPeriod(app core.App, start time.Time, days int, period string) (int, error) {
	res, err := app.NonconcurrentDB().NewQuery(rollupSQL).Bind(dbx.Params{
		"start":  dateTime(start),
		"end":    dateTime(start.AddDate(0, 0, days)),
		"date":   start.Format(dayLayout),
		"period": period,
		"now":    dateTime(time.Now()),
	}).Execute()
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// RollupDocumentInsights is RollupDocumentInsightsTask: it rolls up today and
// the two days before it (UTC) into daily insights. It returns how many rows
// it wrote.
func RollupDocumentInsights(ctx context.Context, app core.App, now time.Time, _ int) (int, error) {
	today := now.UTC().Truncate(24 * time.Hour)
	total := 0
	for offset := recomputeDays; offset >= 0; offset-- {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := RollupPeriod(app, today.AddDate(0, 0, -offset), 1, periodDay)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// RollupWeeklyDocumentInsights is RollupWeeklyDocumentInsightsTask: the daily
// insights of live documents from ISO weeks (Monday to Sunday) that ended
// more than 30 days before today are replaced by one weekly insight per
// document, recomputed from the source tables. Daily rows of deleted
// documents stay, as no weekly row replaces them. It returns how many weeks
// it rolled up.
func RollupWeeklyDocumentInsights(ctx context.Context, app core.App, now time.Time, _ int) (int, error) {
	today := now.UTC().Truncate(24 * time.Hour)
	cutoff := today.AddDate(0, 0, -weeklyCutoffDays).Format(dayLayout)
	weekCutoff := today.AddDate(0, 0, -(weeklyCutoffDays + 6)).Format("2006-01-02")

	// date(d, '-6 days', 'weekday 1') is the Monday on or before d.
	var weeks []string
	err := app.DB().NewQuery(`
SELECT DISTINCT date(di.[[date]], '-6 days', 'weekday 1') AS [[week]]
FROM {{document_insights}} di JOIN {{documents}} d ON d.[[id]] = di.[[documentId]] AND d.[[deletedAt]] = ''
WHERE di.[[period]] = 'day' AND di.[[date]] < {:cutoff} AND date(di.[[date]], '-6 days', 'weekday 1') < {:weekCutoff}
ORDER BY [[week]]`).Bind(dbx.Params{"cutoff": cutoff, "weekCutoff": weekCutoff}).Column(&weeks)
	if err != nil {
		return 0, err
	}
	for i, week := range weeks {
		if err := ctx.Err(); err != nil {
			return i, err
		}
		start, err := time.Parse("2006-01-02", week)
		if err != nil {
			return i, err
		}
		err = app.RunInTransaction(func(tx core.App) error {
			if _, err := RollupPeriod(tx, start, 7, periodWeek); err != nil {
				return err
			}
			_, err := tx.DB().NewQuery(`
DELETE FROM {{document_insights}}
WHERE [[period]] = 'day' AND [[date]] >= {:start} AND [[date]] < {:end}
  AND [[documentId]] IN (SELECT [[id]] FROM {{documents}} WHERE [[deletedAt]] = '')`).Bind(dbx.Params{
				"start": start.Format(dayLayout), "end": start.AddDate(0, 0, 7).Format(dayLayout),
			}).Execute()
			return err
		})
		if err != nil {
			return i, err
		}
	}
	return len(weeks), nil
}
