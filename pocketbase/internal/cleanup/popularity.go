package cleanup

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/env"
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
	// other hours do nothing (POPULARITY_UPDATE_INTERVAL_HOURS). 0 or less
	// means the default, 12.
	IntervalHours int
}

// PopularityConfigFromEnv reads the configuration, with Outline's defaults.
// Values that are not finite numbers, negative weeks and intervals below one
// hour are ignored, as Outline's env validation rejects NaN and infinities.
func PopularityConfigFromEnv() PopularityConfig {
	cfg := PopularityConfig{Gravity: 0.7, ThresholdWeeks: 2, IntervalHours: defaultPopularityIntervalHours}
	if v, err := strconv.ParseFloat(env.Get("POPULARITY_GRAVITY"), 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
		cfg.Gravity = v
	}
	if v, err := strconv.Atoi(env.Get("POPULARITY_ACTIVITY_THRESHOLD_WEEKS")); err == nil && v >= 0 {
		cfg.ThresholdWeeks = v
	}
	if v, err := strconv.Atoi(env.Get("POPULARITY_UPDATE_INTERVAL_HOURS")); err == nil && v > 0 {
		cfg.IntervalHours = v
	}
	return cfg
}

const (
	// defaultPopularityIntervalHours is POPULARITY_UPDATE_INTERVAL_HOURS's
	// default.
	defaultPopularityIntervalHours = 12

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

// due reports whether a run scheduled at scheduledAt that starts at now
// recomputes scores: runs scheduled at hours that are a multiple of
// IntervalHours do. So does a run that starts late, once such an hour has
// begun, as the queue drops the cron run of that hour while this one is still
// pending or running (jobs.Cron keys its runs).
func (c PopularityConfig) due(scheduledAt, now time.Time) bool {
	interval := c.IntervalHours
	if interval <= 0 {
		interval = defaultPopularityIntervalHours
	}
	isDue := func(t time.Time) bool { return t.Local().Hour()%interval == 0 }
	for t := scheduledAt; t.Before(now); t = t.Add(time.Hour) {
		if isDue(t) {
			return true
		}
	}
	return isDue(now)
}

// UpdatePopularityScores is UpdateDocumentsPopularityScoreTask. It recomputes
// the popularityScore of every published, live document that had activity in
// the last ThresholdWeeks (by its daily insights), or still has a score, so
// that dormant documents decay to zero. The score sums each day's weighted
// activity divided by its age in hours (plus two) to the power of Gravity.
// It returns how many documents it updated.
func UpdatePopularityScores(ctx context.Context, app core.App, cfg PopularityConfig, now time.Time) (int, error) {
	today := utcDay(now)
	window := dbx.Params{
		"from": dateTime(today.AddDate(0, 0, -7*cfg.ThresholdWeeks)),
		"to":   dateTime(today),
	}
	var ids []string
	err := app.DB().NewQuery(`
SELECT d.[[id]] FROM {{documents}} d
WHERE d.[[publishedAt]] != '' AND d.[[deletedAt]] = '' AND d.[[id]] IN (
  SELECT [[documentId]] FROM {{document_insights}} WHERE [[date]] >= {:from} AND [[date]] <= {:to}
  UNION SELECT [[id]] FROM {{documents}} WHERE [[popularityScore]] > 0
)`).Bind(window).Column(&ids)
	if err != nil {
		return 0, err
	}
	total := 0
	for batch := range slices.Chunk(ids, popularityBatch) {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		if err := updateScores(app, cfg.Gravity, batch, window, today); err != nil {
			return total, err
		}
		total += len(batch)
	}
	return total, nil
}

// updateScores computes and stores, in one statement, the scores of the
// documents ids from their insights in the window.
func updateScores(app core.App, gravity float64, ids []string, window dbx.Params, today time.Time) error {
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	var rows []struct {
		DocumentID string         `db:"documentId"`
		Date       types.DateTime `db:"date"`
		Revisions  float64        `db:"revisionCount"`
		Comments   float64        `db:"commentCount"`
		Reactions  float64        `db:"reactionCount"`
		Views      float64        `db:"viewCount"`
	}
	err = app.DB().Select("documentId", "date", "revisionCount", "commentCount", "reactionCount", "viewCount").
		From("document_insights").
		Where(dbx.NewExp(inJSON("documentId")+" AND [[date]] >= {:from} AND [[date]] <= {:to}",
			dbx.Params{"ids": string(idsJSON), "from": window["from"], "to": window["to"]})).
		All(&rows)
	if err != nil {
		return err
	}
	scores := make(map[string]float64, len(ids))
	for _, id := range ids {
		scores[id] = 0
	}
	for _, r := range rows {
		hours := math.Max(today.Sub(r.Date.Time()).Hours()+popularityTimeOffsetHours, 0.1)
		activity := r.Revisions*revisionWeight + r.Comments*commentWeight + r.Reactions*reactionWeight + r.Views*viewWeight
		scores[r.DocumentID] += activity / math.Pow(hours, gravity)
	}
	scoresJSON, err := json.Marshal(scores)
	if err != nil {
		return err
	}
	_, err = app.DB().NewQuery(`
UPDATE {{documents}} SET [[popularityScore]] = (SELECT [[value]] FROM json_each({:scores}) WHERE [[key]] = [[documents.id]])
WHERE [[id]] IN (SELECT [[key]] FROM json_each({:scores}))`).Bind(dbx.Params{"scores": string(scoresJSON)}).Execute()
	return err
}
