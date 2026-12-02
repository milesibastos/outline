package cleanup

import (
	"context"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
)

// PopularityConfig tunes UpdateDocumentsPopularityScoreTask, from the
// POPULARITY_* variables of Outline's env.ts.
type PopularityConfig struct {
	// Gravity is how fast activity decays with age (POPULARITY_GRAVITY).
	Gravity float64
	// ThresholdWeeks is how far back activity counts
	// (POPULARITY_ACTIVITY_THRESHOLD_WEEKS).
	ThresholdWeeks int
	// IntervalHours is how often scores are recomputed: runs scheduled at
	// other hours do nothing (POPULARITY_UPDATE_INTERVAL_HOURS).
	IntervalHours int
}

// PopularityConfigFromEnv reads the configuration, with Outline's defaults.
func PopularityConfigFromEnv() PopularityConfig {
	cfg := PopularityConfig{Gravity: 0.7, ThresholdWeeks: 2, IntervalHours: 12}
	if v, err := strconv.ParseFloat(os.Getenv("POPULARITY_GRAVITY"), 64); err == nil {
		cfg.Gravity = v
	}
	if v, err := strconv.Atoi(os.Getenv("POPULARITY_ACTIVITY_THRESHOLD_WEEKS")); err == nil {
		cfg.ThresholdWeeks = v
	}
	if v, err := strconv.Atoi(os.Getenv("POPULARITY_UPDATE_INTERVAL_HOURS")); err == nil && v > 0 {
		cfg.IntervalHours = v
	}
	return cfg
}

const (
	// popularityTimeOffsetHours is added to the age of activity so that brand
	// new content does not outscore content a few hours old by far.
	popularityTimeOffsetHours = 2

	// popularityBatch is how many documents one transaction updates.
	popularityBatch = 100
)

// Weights of each kind of activity in the score.
const (
	revisionWeight = 1.0
	commentWeight  = 1.2
	reactionWeight = 0.8
	viewWeight     = 0.5
)

// UpdatePopularityScores is UpdateDocumentsPopularityScoreTask. Unless the
// run was scheduled at an hour that is not a multiple of IntervalHours, it
// recomputes the popularityScore of every published, live document that had
// activity in the last ThresholdWeeks (by its daily insights), or still has
// a score, so that dormant documents decay to zero. The score sums each
// day's weighted activity divided by its age in hours (plus two) to the
// power of Gravity. It returns how many documents it updated.
func UpdatePopularityScores(ctx context.Context, app core.App, cfg PopularityConfig, scheduledAt, now time.Time) (int, error) {
	if scheduledAt.Local().Hour()%cfg.IntervalHours != 0 {
		return 0, nil
	}
	today := now.UTC().Truncate(24 * time.Hour)
	params := dbx.Params{
		"from": today.AddDate(0, 0, -7*cfg.ThresholdWeeks).Format(dayLayout),
		"to":   today.Format(dayLayout),
	}

	total := 0
	last := ""
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		// Candidates come from two indexed queries, each limited, so the
		// lowest ids of their union are the next page. Only published, live
		// documents among them are scored.
		params["last"] = last
		params["limit"] = popularityBatch
		var page []struct {
			ID       string `db:"id"`
			Eligible bool   `db:"eligible"`
		}
		err := app.DB().NewQuery(`
SELECT c.[[id]], (d.[[id]] IS NOT NULL) AS [[eligible]]
FROM (
  SELECT * FROM (SELECT DISTINCT [[documentId]] AS [[id]] FROM {{document_insights}}
    WHERE [[date]] >= {:from} AND [[date]] <= {:to} AND [[documentId]] > {:last} ORDER BY [[documentId]] LIMIT {:limit})
  UNION
  SELECT * FROM (SELECT [[id]] FROM {{documents}} WHERE [[popularityScore]] > 0 AND [[id]] > {:last} ORDER BY [[id]] LIMIT {:limit})
) c
LEFT JOIN {{documents}} d ON d.[[id]] = c.[[id]] AND d.[[publishedAt]] != '' AND d.[[deletedAt]] = ''
ORDER BY c.[[id]] LIMIT {:limit}`).Bind(params).All(&page)
		if err != nil || len(page) == 0 {
			return total, err
		}
		last = page[len(page)-1].ID
		var ids []string
		for _, c := range page {
			if c.Eligible {
				ids = append(ids, c.ID)
			}
		}
		if len(ids) > 0 {
			n, err := updateScores(app, cfg, ids, params, today)
			total += n
			if err != nil {
				return total, err
			}
		}
		if len(page) < popularityBatch {
			return total, nil
		}
	}
}

// updateScores computes and stores the scores of the documents ids.
func updateScores(app core.App, cfg PopularityConfig, ids []string, params dbx.Params, today time.Time) (int, error) {
	in := make([]any, len(ids))
	for i, id := range ids {
		in[i] = id
	}
	var rows []struct {
		DocumentID string         `db:"documentId"`
		Date       types.DateTime `db:"date"`
		Revisions  float64        `db:"revisionCount"`
		Comments   float64        `db:"commentCount"`
		Reactions  float64        `db:"reactionCount"`
		Views      float64        `db:"viewCount"`
	}
	err := app.DB().Select("documentId", "date", "revisionCount", "commentCount", "reactionCount", "viewCount").
		From("document_insights").
		Where(dbx.In("documentId", in...)).
		AndWhere(dbx.NewExp("[[date]] >= {:from} AND [[date]] <= {:to}", params)).
		All(&rows)
	if err != nil {
		return 0, err
	}
	scores := make(map[string]float64, len(ids))
	for _, r := range rows {
		hours := math.Max(today.Sub(r.Date.Time()).Hours()+popularityTimeOffsetHours, 0.1)
		activity := r.Revisions*revisionWeight + r.Comments*commentWeight + r.Reactions*reactionWeight + r.Views*viewWeight
		scores[r.DocumentID] += activity / math.Pow(hours, cfg.Gravity)
	}
	err = app.RunInTransaction(func(tx core.App) error {
		for _, id := range ids {
			_, err := tx.DB().Update("documents", dbx.Params{"popularityScore": scores[id]}, dbx.HashExp{"id": id}).Execute()
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(ids), nil
}
