package cleanup

import (
	"context"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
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

// newUUID is an SQL expression for a random (version 4) UUID, the id format
// of Outline's tables.
const newUUID = "lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' || substr(hex(randomblob(2)), 2) || '-' || " +
	"substr('89ab', 1 + (abs(random()) % 4), 1) || substr(hex(randomblob(2)), 2) || '-' || hex(randomblob(6)))"

// rollupSQL is DocumentInsight.rollupPeriod for SQLite: the activity of
// every document that is not deleted, between {:start} and {:end}, upserted
// as the {:period} row dated {:start}. Each source table is counted by
// document on its own, and documents are joined once at the end.
const rollupSQL = `
WITH activity AS (
  SELECT [[documentId]], COUNT(*) AS views, COUNT(DISTINCT [[userId]]) AS viewers,
    0 AS comments, 0 AS reactions, 0 AS revisions, 0 AS editors
  FROM {{events}}
  WHERE [[name]] = 'views.create' AND [[createdAt]] >= {:start} AND [[createdAt]] < {:end}
  GROUP BY [[documentId]]
  UNION ALL
  SELECT [[documentId]], 0, 0, COUNT(*), 0, 0, 0
  FROM {{comments}}
  WHERE [[createdAt]] >= {:start} AND [[createdAt]] < {:end}
  GROUP BY [[documentId]]
  UNION ALL
  SELECT c.[[documentId]], 0, 0, 0, COUNT(*), 0, 0
  FROM {{reactions}} rx JOIN {{comments}} c ON c.[[id]] = rx.[[commentId]]
  WHERE rx.[[createdAt]] >= {:start} AND rx.[[createdAt]] < {:end}
  GROUP BY c.[[documentId]]
  UNION ALL
  SELECT [[documentId]], 0, 0, 0, 0, COUNT(*), COUNT(DISTINCT [[userId]])
  FROM {{revisions}}
  WHERE [[createdAt]] >= {:start} AND [[createdAt]] < {:end}
  GROUP BY [[documentId]]
)
INSERT INTO {{document_insights}} (
  [[id]], [[documentId]], [[teamId]], [[date]], [[period]],
  [[viewCount]], [[viewerCount]], [[commentCount]], [[reactionCount]], [[revisionCount]], [[editorCount]],
  [[createdAt]], [[updatedAt]]
)
SELECT ` + newUUID + `, d.[[id]], d.[[teamId]], {:start}, {:period},
  SUM(a.views), SUM(a.viewers), SUM(a.comments), SUM(a.reactions), SUM(a.revisions), SUM(a.editors),
  {:now}, {:now}
FROM activity a JOIN {{documents}} d ON d.[[id]] = a.[[documentId]]
WHERE d.[[deletedAt]] = ''
GROUP BY d.[[id]]
ON CONFLICT ([[documentId]], [[date]], [[period]]) DO UPDATE SET
  [[viewCount]] = excluded.[[viewCount]],
  [[viewerCount]] = excluded.[[viewerCount]],
  [[commentCount]] = excluded.[[commentCount]],
  [[reactionCount]] = excluded.[[reactionCount]],
  [[revisionCount]] = excluded.[[revisionCount]],
  [[editorCount]] = excluded.[[editorCount]],
  [[updatedAt]] = excluded.[[updatedAt]]`

// rollupPeriod is DocumentInsight.rollupPeriod: it counts each live
// document's activity in the days days from start (a UTC day), and upserts
// it as the document's insight of period dated start. Documents with no
// activity get no row. It returns how many rows it wrote.
func rollupPeriod(app core.App, start time.Time, days int, period string) (int, error) {
	res, err := app.NonconcurrentDB().NewQuery(rollupSQL).Bind(dbx.Params{
		"start":  dateTime(start),
		"end":    dateTime(start.AddDate(0, 0, days)),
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
	today := utcDay(now)
	total := 0
	for offset := recomputeDays; offset >= 0; offset-- {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := rollupPeriod(app, today.AddDate(0, 0, -offset), 1, periodDay)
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
	// Weeks that start before today-36 end before the 30-day cutoff, and
	// their days are exactly the days before the first Monday from then.
	end := utcDay(now).AddDate(0, 0, -(weeklyCutoffDays + 6))
	end = end.AddDate(0, 0, (8-int(end.Weekday()))%7)
	params := dbx.Params{"day": periodDay, "end": dateTime(end)}

	// date(d, '-6 days', 'weekday 1') is the Monday on or before d. Rows
	// without a date have no week (date() is NULL), so they are skipped.
	var weeks []string
	err := app.DB().NewQuery(`
SELECT DISTINCT date(di.[[date]], '-6 days', 'weekday 1') AS [[week]]
FROM {{document_insights}} di JOIN {{documents}} d ON d.[[id]] = di.[[documentId]] AND d.[[deletedAt]] = ''
WHERE di.[[period]] = {:day} AND di.[[date]] != '' AND di.[[date]] < {:end}
ORDER BY [[week]]`).Bind(params).Column(&weeks)
	if err != nil {
		return 0, err
	}
	for i, week := range weeks {
		if err := ctx.Err(); err != nil {
			return i, err
		}
		start, err := time.Parse(time.DateOnly, week)
		if err != nil {
			return i, err
		}
		err = app.RunInTransaction(func(tx core.App) error {
			if _, err := rollupPeriod(tx, start, 7, periodWeek); err != nil {
				return err
			}
			_, err := tx.DB().NewQuery(`
DELETE FROM {{document_insights}}
WHERE [[period]] = {:day} AND [[date]] >= {:start} AND [[date]] < {:end}
  AND EXISTS (SELECT 1 FROM {{documents}} d WHERE d.[[id]] = [[document_insights.documentId]] AND d.[[deletedAt]] = '')`).Bind(dbx.Params{
				"day": periodDay, "start": dateTime(start), "end": dateTime(start.AddDate(0, 0, 7)),
			}).Execute()
			return err
		})
		if err != nil {
			return i, err
		}
	}
	return len(weeks), nil
}
