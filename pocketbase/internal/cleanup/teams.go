package cleanup

import (
	"context"
	"fmt"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// CleanupDeletedTeamTask is the Node task that permanently deletes one
// deleted team, scheduled with CleanupDeletedTeamProps.
const CleanupDeletedTeamTask = "CleanupDeletedTeamTask"

// CleanupDeletedTeamProps is CleanupDeletedTeamTask's payload.
type CleanupDeletedTeamProps struct {
	TeamID string `json:"teamId"`
}

// CleanupDeletedTeam is CleanupDeletedTeamTask: it destroys the team with
// DestroyTeam, unless another team is being destroyed, in which case the team
// is skipped and the next CleanupDeletedTeamsTask run schedules it again.
func CleanupDeletedTeam(ctx context.Context, app core.App, pub events.Publisher, teamID string) error {
	if !destroying.TryLock() {
		app.Logger().Info("Another team is being destroyed, skipping", "teamId", teamID)
		return nil
	}
	defer destroying.Unlock()
	return DestroyTeam(ctx, app, pub, teamID)
}

// ScheduleDeletedTeams is CleanupDeletedTeamsTask: it schedules
// CleanupDeletedTeamTask for up to limit teams (no limit when 0) deleted more
// than 30 days before now, once per team at a time.
func ScheduleDeletedTeams(app core.App, q *jobs.Queue, now time.Time, limit int) error {
	var ids []string
	err := app.DB().Select("id").From("teams").
		Where(dbx.NewExp("[[deletedAt]] != '' AND [[deletedAt]] < {:cutoff}", dbx.Params{"cutoff": dateTime(now.AddDate(0, 0, -30))})).
		Limit(sqlLimit(limit)).
		Column(&ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		err := q.EnqueueWith(app, CleanupDeletedTeamTask, CleanupDeletedTeamProps{TeamID: id}, jobs.Options{Key: id})
		if err != nil {
			return err
		}
	}
	return nil
}

// DestroyTeam is teamPermanentDeleter: it permanently deletes a deleted team
// and everything that belongs to it, then records a teams.destroy event. Like
// Outline it commits in batches rather than in one transaction, so an
// interrupted run leaves part of the data, and running it again finishes the
// job.
//
// Records are deleted through the app so that PocketBase's cascades and the
// models' hooks run (attachments remove their files). Rows of the largest
// tables that nothing references are deleted with SQL. Nothing is audited.
func DestroyTeam(ctx context.Context, app core.App, pub events.Publisher, teamID string) error {
	team, err := app.FindRecordById("teams", teamID)
	if err != nil {
		return err
	}
	if team.GetString("deletedAt") == "" {
		return fmt.Errorf("cannot permanently delete %s team: delete it and try again", teamID)
	}
	app.Logger().Info("Permanently destroying team", "teamId", teamID, "name", team.GetString("name"))
	ctx = reqctx.WithoutEvent(ctx)
	byTeam := dbx.HashExp{"teamId": teamID}
	params := dbx.Params{"team": teamID}
	const teamUsers = "SELECT [[id]] FROM {{users}} WHERE [[teamId]] = {:team}"

	// API keys, events, search queries and views reference users and teams
	// by plain ids, and nothing references them.
	for table, where := range map[string]string{
		"apiKeys":        "[[userId]] IN (" + teamUsers + ")",
		"events":         "[[teamId]] = {:team} OR [[actorId]] IN (" + teamUsers + ")",
		"search_queries": "[[teamId]] = {:team}",
		"views":          "[[userId]] IN (" + teamUsers + ")",
	} {
		if _, err := deleteInBatches(ctx, app, table, where, params, 0); err != nil {
			return err
		}
	}

	// Documents cascade to their revisions, comments, shares, stars and the
	// rest, but not to their children, which deleteRecords detaches first.
	// They go before their collections, so that a batch of collections does
	// not cascade to every document in one transaction. Collections and
	// authentications hold their team as a plain id, which the sweep below
	// does not find.
	for _, c := range []string{"documents", "collections", "authentications"} {
		if err := deleteRecords(ctx, app, c, byTeam); err != nil {
			return err
		}
	}

	// Every other collection with a relation to the team (attachments
	// included, whose files go with them), before its users, as some of
	// them reference users through required relations without a cascade.
	cols, err := app.FindAllCollections(core.CollectionTypeBase)
	if err != nil {
		return err
	}
	for _, c := range cols {
		if c.Name == "users" {
			continue
		}
		for _, f := range c.Fields {
			if rel, ok := f.(*core.RelationField); ok && rel.CollectionId == team.Collection().Id {
				if err := deleteRecords(ctx, app, c.Name, dbx.HashExp{f.GetName(): teamID}); err != nil {
					return err
				}
			}
		}
	}
	if err := deleteRecords(ctx, app, "users", byTeam); err != nil {
		return err
	}

	return app.RunInTransaction(func(tx core.App) error {
		if err := tx.WithContext(ctx).Delete(team); err != nil {
			return err
		}
		evCtx := reqctx.WithEvent(ctx, reqctx.EventOptions{})
		return events.Record(evCtx, tx, pub, team, "destroy", nil)
	})
}

// teamBatch is how many records one transaction deletes while a team is
// destroyed, as findAllInBatches' batchLimit in teamPermanentDeleter.
const teamBatch = 100

// destroying is held while a team is destroyed: like the
// "CleanupDeletedTeamTask" MutexLock, only one team is destroyed at a time.
var destroying sync.Mutex

// registerTeams registers CleanupDeletedTeamsTask and CleanupDeletedTeamTask.
func registerTeams(q *jobs.Queue) {
	q.Cron("CleanupDeletedTeamsTask", jobs.Hourly, 0, func(_ context.Context, app core.App, props jobs.CronProps) error {
		return ScheduleDeletedTeams(app, q, time.Now(), props.Limit)
	})
	jobs.Define(q, CleanupDeletedTeamTask, jobs.TaskOptions{MaxAttempts: 1, Priority: jobs.PriorityBackground},
		func(ctx context.Context, app core.App, props CleanupDeletedTeamProps) error {
			return CleanupDeletedTeam(ctx, app, q, props.TeamID)
		})
}

// deleteRecords deletes the records of collection that match where, through
// the app, a batch per transaction.
//
// A relation of the collection to itself that cascades, such as a document's
// parent, would delete a record's whole subtree in its batch's transaction.
// So the batch's records are first detached from the records that point to
// them, which match where as well and go in a later batch.
func deleteRecords(ctx context.Context, app core.App, collection string, where dbx.Expression) error {
	c, err := app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return err
	}
	var selfCascade []string
	for _, f := range c.Fields {
		if rel, ok := f.(*core.RelationField); ok && rel.CollectionId == c.Id && rel.CascadeDelete && !rel.IsMultiple() {
			selfCascade = append(selfCascade, rel.Name)
		}
	}
	for {
		var recs []*core.Record
		if err := app.RecordQuery(collection).AndWhere(where).Limit(teamBatch).All(&recs); err != nil {
			return err
		}
		if len(recs) == 0 {
			return nil
		}
		ids := make([]any, len(recs))
		for i, r := range recs {
			ids[i] = r.Id
		}
		err := app.RunInTransaction(func(tx core.App) error {
			for _, field := range selfCascade {
				_, err := tx.DB().Update(c.Name, dbx.Params{field: ""}, dbx.In(field, ids...)).Execute()
				if err != nil {
					return err
				}
			}
			for _, r := range recs {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := tx.WithContext(ctx).Delete(r); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
}
