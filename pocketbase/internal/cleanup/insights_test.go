package cleanup_test

import (
	"context"
	"maps"
	"math"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func (f *fixture) view(t *testing.T, doc, user *core.Record, at time.Time) {
	t.Helper()
	f.createdAt(t, "events", at, map[string]any{"name": "views.create", "teamId": f.team.Id, "userId": user.Id, "documentId": doc.Id})
}

func (f *fixture) comment(t *testing.T, doc, user *core.Record, at time.Time) *core.Record {
	t.Helper()
	return f.createdAt(t, "comments", at, map[string]any{"documentId": doc.Id, "createdById": user.Id, "data": map[string]any{"type": "doc"}})
}

func (f *fixture) revision(t *testing.T, doc, user *core.Record, at time.Time) {
	t.Helper()
	f.createdAt(t, "revisions", at, map[string]any{"documentId": doc.Id, "userId": user.Id, "title": "Doc", "version": 1})
}

// insights returns the document's insights, oldest first.
func (f *fixture) insights(t *testing.T, doc *core.Record) []*core.Record {
	t.Helper()
	recs, err := f.app.FindRecordsByFilter("document_insights", "documentId = {:id}", "date", 0, 0, dbx.Params{"id": doc.Id})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// insight returns the document's daily insight for the UTC day of at.
func (f *fixture) insight(t *testing.T, doc *core.Record, at time.Time) *core.Record {
	t.Helper()
	for _, r := range f.insights(t, doc) {
		if r.GetDateTime("date").Time().Equal(at.UTC().Truncate(day)) && r.GetString("period") == "day" {
			return r
		}
	}
	t.Fatalf("no insight for %s", at.Format(time.DateOnly))
	return nil
}

func (f *fixture) dailyInsight(t *testing.T, doc *core.Record, at time.Time, counts map[string]any) {
	t.Helper()
	data := map[string]any{"documentId": doc.Id, "teamId": f.team.Id, "date": at.UTC().Truncate(day), "period": "day"}
	maps.Copy(data, counts)
	f.save(t, "document_insights", data)
}

// yesterdayNoon is the middle of yesterday (UTC), so that "yesterday" is the
// same day whatever the time of the run.
func (f *fixture) yesterdayNoon() time.Time {
	return f.now.UTC().Truncate(day).Add(-12 * time.Hour)
}

func (f *fixture) rollup(t *testing.T) {
	t.Helper()
	if _, err := cleanup.RollupDocumentInsights(context.Background(), f.app, f.now, 0); err != nil {
		t.Fatal(err)
	}
}

// --- DocumentInsight.test.ts ------------------------------------------------

// Ports DocumentInsight.rollupPeriod's tests. Node splits each run into
// document UUID ranges ("skips documents outside the partition UUID range"),
// which this SQLite port has no use for: it rolls up every document at once.
func TestDocumentInsightRollupPeriod(t *testing.T) {
	rollup := func(t *testing.T, f *fixture, start time.Time, days int, period string) int {
		t.Helper()
		n, err := cleanup.RollupPeriod(f.app, start.UTC().Truncate(day), days, period)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// The other cases share an app, each with a document of its own.
	f := setup(t)

	// weekStart is the Monday (UTC) of the ISO week 60 days ago.
	weekStart := startOfISOWeek(f.ago(60 * day))

	t.Run("writes nothing when no source activity exists in the window", func(t *testing.T) {
		// An app of its own, as the count is of every document, which
		// Node scopes to this document's UUID partition.
		empty := setup(t)
		doc := empty.document(t, nil)
		if n := rollup(t, empty, empty.ago(day), 1, "day"); n != 0 {
			t.Fatalf("%d upserted", n)
		}
		if rows := empty.insights(t, doc); len(rows) != 0 {
			t.Fatalf("%d insights", len(rows))
		}
	})
	t.Run("respects the window boundaries and excludes events outside it", func(t *testing.T) {
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		target := f.ago(10 * day).UTC().Truncate(day).Add(12 * time.Hour)
		for _, at := range []time.Time{target.Add(-day), target, target.Add(day)} {
			f.view(t, doc, f.admin, at)
		}
		rollup(t, f, target, 1, "day")
		if in := f.insight(t, doc, target); in.GetInt("viewCount") != 1 {
			t.Fatalf("views %d", in.GetInt("viewCount"))
		}
	})
	t.Run("aggregates a 7-day window into a single weekly row", func(t *testing.T) {
		other := testutil.User(t, f.app, f.team, "b@example.com", "member")
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		monday := weekStart
		f.view(t, doc, f.admin, monday.AddDate(0, 0, 1))
		f.view(t, doc, f.admin, monday.AddDate(0, 0, 3))
		f.view(t, doc, other, monday.AddDate(0, 0, 5))
		f.revision(t, doc, other, monday.AddDate(0, 0, 2))
		rollup(t, f, monday, 7, "week")
		rows := f.insights(t, doc)
		if len(rows) != 1 {
			t.Fatalf("%d insights", len(rows))
		}
		in := rows[0]
		if in.GetString("period") != "week" || !in.GetDateTime("date").Time().Equal(monday) ||
			in.GetInt("viewCount") != 3 || in.GetInt("viewerCount") != 2 || in.GetInt("revisionCount") != 1 || in.GetInt("editorCount") != 1 {
			t.Fatalf("unexpected insight %v", in.FieldsData())
		}
	})
	t.Run("counts reactions on older comments when the reaction is in-window", func(t *testing.T) {
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		target := f.ago(2 * day).UTC().Truncate(day).Add(12 * time.Hour)
		older := f.comment(t, doc, f.admin, target.Add(-30*day))
		f.createdAt(t, "reactions", target, map[string]any{"emoji": "🎉", "commentId": older.Id, "userId": f.admin.Id})
		rollup(t, f, target, 1, "day")
		if in := f.insight(t, doc, target); in.GetInt("commentCount") != 0 || in.GetInt("reactionCount") != 1 {
			t.Fatalf("comments %d, reactions %d", in.GetInt("commentCount"), in.GetInt("reactionCount"))
		}
	})
	t.Run("upserts on (documentId, date, period) and updates counts on re-run", func(t *testing.T) {
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		target := f.yesterdayNoon()
		f.view(t, doc, f.admin, target)
		rollup(t, f, target, 1, "day")
		f.view(t, doc, f.admin, target)
		rollup(t, f, target, 1, "day")
		if rows := f.insights(t, doc); len(rows) != 1 || rows[0].GetInt("viewCount") != 2 {
			t.Fatalf("unexpected insights %v", rows)
		}
	})
	t.Run("stores daily and weekly rows for the same start date side-by-side", func(t *testing.T) {
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		monday := weekStart
		f.view(t, doc, f.admin, monday)
		rollup(t, f, monday, 1, "day")
		rollup(t, f, monday, 7, "week")
		rows := f.insights(t, doc)
		periods := map[string]int{}
		for _, r := range rows {
			if !r.GetDateTime("date").Time().Equal(monday) {
				t.Fatalf("unexpected date %v", r.GetDateTime("date"))
			}
			periods[r.GetString("period")] = r.GetInt("viewCount")
		}
		if len(rows) != 2 || periods["day"] != 1 || periods["week"] != 1 {
			t.Fatalf("unexpected insights %v", periods)
		}
	})
}

// --- RollupDocumentInsightsTask.test.ts ----------------------------------------

func TestRollupDocumentInsights(t *testing.T) {
	t.Run("writes nothing when no source activity exists", func(t *testing.T) {
		f := setup(t)
		f.document(t, nil)
		f.rollup(t)
		if n, _ := f.app.CountRecords("document_insights"); n != 0 {
			t.Fatalf("%d insights", n)
		}
	})

	t.Run("rolls up view events into viewCount and viewerCount", func(t *testing.T) {
		f := setup(t)
		other := testutil.User(t, f.app, f.team, "b@example.com", "member")
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		y := f.yesterdayNoon()
		f.view(t, doc, f.admin, y)
		f.view(t, doc, f.admin, y)
		f.view(t, doc, other, y)
		f.rollup(t)
		in := f.insight(t, doc, y)
		if in.GetInt("viewCount") != 3 || in.GetInt("viewerCount") != 2 {
			t.Fatalf("views %d, viewers %d", in.GetInt("viewCount"), in.GetInt("viewerCount"))
		}
		if in.GetString("teamId") != f.team.Id || len(in.Id) != 36 {
			t.Fatalf("team %q, id %q", in.GetString("teamId"), in.Id)
		}
	})

	t.Run("rolls up comments and reactions without double-counting", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		y := f.yesterdayNoon()
		older := f.comment(t, doc, f.admin, f.ago(10*day))
		f.comment(t, doc, f.admin, y)
		f.createdAt(t, "reactions", y, map[string]any{"emoji": "🎉", "commentId": older.Id, "userId": f.admin.Id})
		f.rollup(t)
		in := f.insight(t, doc, y)
		if in.GetInt("commentCount") != 1 || in.GetInt("reactionCount") != 1 {
			t.Fatalf("comments %d, reactions %d", in.GetInt("commentCount"), in.GetInt("reactionCount"))
		}
	})

	t.Run("rolls up revisions into revisionCount and editorCount", func(t *testing.T) {
		f := setup(t)
		other := testutil.User(t, f.app, f.team, "b@example.com", "member")
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		y := f.yesterdayNoon()
		f.revision(t, doc, f.admin, y)
		f.revision(t, doc, f.admin, y)
		f.revision(t, doc, other, y)
		f.rollup(t)
		in := f.insight(t, doc, y)
		if in.GetInt("revisionCount") != 3 || in.GetInt("editorCount") != 2 {
			t.Fatalf("revisions %d, editors %d", in.GetInt("revisionCount"), in.GetInt("editorCount"))
		}
	})

	t.Run("is idempotent when re-run for the same day", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		y := f.yesterdayNoon()
		f.view(t, doc, f.admin, y)
		f.rollup(t)
		f.rollup(t)
		rows := f.insights(t, doc)
		if len(rows) != 1 || rows[0].GetInt("viewCount") != 1 {
			t.Fatalf("%d rows", len(rows))
		}
	})

	t.Run("excludes deleted documents", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now, "deletedAt": f.now})
		f.view(t, doc, f.admin, f.yesterdayNoon())
		f.rollup(t)
		if rows := f.insights(t, doc); len(rows) != 0 {
			t.Fatalf("%d rows", len(rows))
		}
	})

	t.Run("includes unpublished documents", func(t *testing.T) {
		f := setup(t)
		draft := f.document(t, nil)
		y := f.yesterdayNoon()
		f.revision(t, draft, f.admin, y)
		f.rollup(t)
		if in := f.insight(t, draft, y); in.GetInt("revisionCount") != 1 {
			t.Fatalf("revisions %d", in.GetInt("revisionCount"))
		}
	})
}

// --- RollupWeeklyDocumentInsightsTask.test.ts ---------------------------------

func (f *fixture) rollupWeekly(t *testing.T) {
	t.Helper()
	if _, err := cleanup.RollupWeeklyDocumentInsights(context.Background(), f.app, f.now, 0); err != nil {
		t.Fatal(err)
	}
}

// startOfISOWeek is the Monday (UTC) of t's week.
func startOfISOWeek(t time.Time) time.Time {
	d := t.UTC().Truncate(day)
	return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
}

func TestRollupWeeklyDocumentInsights(t *testing.T) {
	t.Run("leaves recent daily rows untouched", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		f.dailyInsight(t, doc, f.ago(5*day), map[string]any{"viewCount": 3})
		f.rollupWeekly(t)
		rows := f.insights(t, doc)
		if len(rows) != 1 || rows[0].GetString("period") != "day" {
			t.Fatalf("%d rows", len(rows))
		}
	})

	t.Run("collapses daily rows older than the cutoff into a weekly row", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		old := f.ago(60 * day)
		f.dailyInsight(t, doc, old, map[string]any{"viewCount": 99})
		f.view(t, doc, f.admin, old)
		f.rollupWeekly(t)
		rows := f.insights(t, doc)
		if len(rows) != 1 {
			t.Fatalf("%d rows", len(rows))
		}
		r := rows[0]
		if r.GetString("period") != "week" || !r.GetDateTime("date").Time().Equal(startOfISOWeek(old)) {
			t.Fatalf("period %q, date %s, want week of %s", r.GetString("period"), r.GetDateTime("date"), startOfISOWeek(old))
		}
		if r.GetInt("viewCount") != 1 || r.GetInt("viewerCount") != 1 {
			t.Fatalf("views %d, viewers %d", r.GetInt("viewCount"), r.GetInt("viewerCount"))
		}
	})

	t.Run("preserves daily rows for soft-deleted documents", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now, "deletedAt": f.now})
		f.dailyInsight(t, doc, f.ago(60*day), map[string]any{"viewCount": 7})
		f.rollupWeekly(t)
		rows := f.insights(t, doc)
		if len(rows) != 1 || rows[0].GetString("period") != "day" || rows[0].GetInt("viewCount") != 7 {
			t.Fatalf("%d rows", len(rows))
		}
	})

	t.Run("is idempotent when re-run", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		old := f.ago(60 * day)
		f.dailyInsight(t, doc, old, map[string]any{"viewCount": 1})
		f.view(t, doc, f.admin, old)
		f.rollupWeekly(t)
		f.rollupWeekly(t)
		rows := f.insights(t, doc)
		if len(rows) != 1 || rows[0].GetString("period") != "week" {
			t.Fatalf("%d rows", len(rows))
		}
	})

	t.Run("skips daily rows without a date", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		f.dailyInsight(t, doc, f.ago(60*day), map[string]any{"viewCount": 1})
		f.view(t, doc, f.admin, f.ago(60*day))
		undated := f.save(t, "document_insights", map[string]any{"documentId": doc.Id, "teamId": f.team.Id, "period": "day"})
		f.rollupWeekly(t)
		if !f.exists(t, "document_insights", undated.Id) {
			t.Fatal("the undated row was deleted")
		}
		if rows := f.insights(t, doc); len(rows) != 2 {
			t.Fatalf("%d rows", len(rows))
		}
	})
}

// --- UpdateDocumentsPopularityScoreTask.test.ts --------------------------------

var popularity = cleanup.PopularityConfig{Gravity: 0.7, ThresholdWeeks: 2, IntervalHours: 12}

func (f *fixture) score(t *testing.T, doc *core.Record) float64 {
	t.Helper()
	return f.get(t, "documents", doc.Id).GetFloat("popularityScore")
}

func (f *fixture) updateScores(t *testing.T) {
	t.Helper()
	if _, err := cleanup.UpdatePopularityScores(context.Background(), f.app, popularity, f.now); err != nil {
		t.Fatal(err)
	}
}

func TestUpdatePopularityScores(t *testing.T) {
	t.Run("should skip execution based on when the run was scheduled", func(t *testing.T) {
		// A fixed winter day, so that no daylight saving change shifts the
		// local hours.
		at := func(hour, minute int) time.Time { return time.Date(2026, 1, 15, hour, minute, 0, 0, time.Local) }
		for _, c := range []struct {
			scheduled, started time.Time
			want               bool
		}{
			{at(0, 5), at(0, 5), true},
			{at(1, 5), at(1, 5), false},
			{at(12, 5), at(12, 5), true},
			{at(23, 5), at(23, 5), false},
			{at(1, 5), at(1, 50), false},
			{at(10, 5), at(11, 55), false},

			// The run of 12:05 was dropped while this one was pending.
			{at(11, 5), at(12, 15), true},
		} {
			if got := cleanup.PopularityDue(popularity, c.scheduled, c.started); got != c.want {
				t.Errorf("due when scheduled at %s and started at %s = %v", c.scheduled.Format(time.Kitchen), c.started.Format(time.Kitchen), got)
			}
		}
		if !cleanup.PopularityDue(cleanup.PopularityConfig{}, at(12, 5), at(12, 5)) {
			t.Error("a zero interval should default to 12 hours")
		}
	})

	// should update popularity score based on revision, view, comment and
	// reaction insights
	for _, field := range []string{"revisionCount", "viewCount", "commentCount", "reactionCount"} {
		t.Run(field, func(t *testing.T) {
			f := setup(t)
			doc := f.document(t, map[string]any{"publishedAt": f.now})
			f.dailyInsight(t, doc, f.ago(day), map[string]any{field: 3})
			f.updateScores(t)
			if s := f.score(t, doc); s <= 0 {
				t.Fatalf("score %v", s)
			}
		})
	}

	t.Run("should give higher score to more recent activity", func(t *testing.T) {
		f := setup(t)
		recent := f.document(t, map[string]any{"publishedAt": f.now})
		older := f.document(t, map[string]any{"publishedAt": f.now})
		f.dailyInsight(t, recent, f.ago(day), map[string]any{"revisionCount": 1})
		f.dailyInsight(t, older, f.ago(5*day), map[string]any{"revisionCount": 1})
		f.updateScores(t)
		if f.score(t, recent) <= f.score(t, older) {
			t.Fatalf("recent %v, older %v", f.score(t, recent), f.score(t, older))
		}
	})

	t.Run("should sum activity across multiple days within the threshold window", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		f.dailyInsight(t, doc, f.ago(day), map[string]any{"viewCount": 2, "commentCount": 1})
		f.dailyInsight(t, doc, f.ago(3*day), map[string]any{"viewCount": 3, "revisionCount": 1})
		f.updateScores(t)

		// (2*0.5 + 1.2) / 26^0.7 + (3*0.5 + 1) / 74^0.7
		want := 2.2/math.Pow(26, 0.7) + 2.5/math.Pow(74, 0.7)
		if s := f.score(t, doc); s < want-1e-9 || s > want+1e-9 {
			t.Fatalf("score %v, want %v", s, want)
		}
	})

	t.Run("should ignore insights outside the threshold window", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		f.dailyInsight(t, doc, f.ago(60*day), map[string]any{"viewCount": 100})
		f.updateScores(t)
		if s := f.score(t, doc); s != 0 {
			t.Fatalf("score %v", s)
		}
	})

	t.Run("should reset score to zero when activity falls outside the window", func(t *testing.T) {
		f := setup(t)
		doc := f.document(t, map[string]any{"publishedAt": f.now})
		f.set(t, doc, dbx.Params{"popularityScore": 5.2})
		f.dailyInsight(t, doc, f.ago(60*day), map[string]any{"viewCount": 100})
		f.updateScores(t)
		if s := f.score(t, doc); s != 0 {
			t.Fatalf("score %v", s)
		}
	})

	t.Run("should only process published and non-deleted documents", func(t *testing.T) {
		f := setup(t)
		draft := f.document(t, nil)
		deleted := f.document(t, map[string]any{"publishedAt": f.now, "deletedAt": f.now})
		f.dailyInsight(t, draft, f.now, map[string]any{"revisionCount": 1})
		f.dailyInsight(t, deleted, f.now, map[string]any{"revisionCount": 1})
		f.updateScores(t)
		if f.score(t, draft) != 0 || f.score(t, deleted) != 0 {
			t.Fatalf("draft %v, deleted %v", f.score(t, draft), f.score(t, deleted))
		}
	})

	t.Run("pages through more documents than a batch", func(t *testing.T) {
		f := setup(t)
		var docs []*core.Record
		for range 250 {
			doc := f.document(t, map[string]any{"publishedAt": f.now})
			f.dailyInsight(t, doc, f.now, map[string]any{"viewCount": 1})
			docs = append(docs, doc)
		}
		n, err := cleanup.UpdatePopularityScores(context.Background(), f.app, popularity, f.now)
		if err != nil || n != 250 {
			t.Fatalf("updated %d, %v", n, err)
		}
		for _, doc := range docs {
			if f.score(t, doc) <= 0 {
				t.Fatal("a document was skipped")
			}
		}
	})
}
