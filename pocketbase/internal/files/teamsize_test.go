package files_test

import (
	"fmt"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestUpdateTeamAttachmentsSize(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Team")
	admin := testutil.User(t, app, team, "admin@example.com", "admin")
	now := time.Now()
	seq := 0
	attachment := func(team *core.Record, user *core.Record, size int, created time.Time) {
		seq++
		rec := testutil.Save(t, app, "attachments", map[string]any{
			"teamId": team.Id, "userId": user.Id, "key": fmt.Sprintf("uploads/%d", seq), "contentType": "image/png", "size": size,
		})
		at, _ := types.ParseDateTime(created)
		if _, err := app.DB().Update("attachments", dbx.Params{"createdAt": at.String()}, dbx.HashExp{"id": rec.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	attachment(team, admin, 100, now)
	attachment(team, admin, 50, now.Add(-10*24*time.Hour))
	idle := testutil.Team(t, app, "Idle")
	idleUser := testutil.User(t, app, idle, "idle@example.com", "admin")
	attachment(idle, idleUser, 7, now.Add(-10*24*time.Hour))

	get := func(id string) *core.Record {
		rec, err := app.FindRecordById("teams", id)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}

	// Only teams with an attachment from the last day are recounted, once
	// each while a recount is pending.
	q := jobs.New(app, jobs.Config{})
	for range 2 {
		if err := files.ScheduleTeamAttachmentsSizes(app, q, now); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	err := app.DB().Select("key").From("_jobs").Where(dbx.HashExp{"name": files.UpdateTeamAttachmentsSizeTask}).Column(&keys)
	if err != nil || len(keys) != 1 || keys[0] != team.Id {
		t.Fatalf("scheduled %v, %v", keys, err)
	}

	if err := files.UpdateTeamAttachmentsSize(app, team.Id); err != nil {
		t.Fatal(err)
	}
	if got := get(team.Id).GetInt("approximateTotalAttachmentsSize"); got != 150 {
		t.Fatalf("size %d, want 150", got)
	}

	// A team without attachments keeps its size.
	empty := testutil.Team(t, app, "Empty")
	if _, err := app.DB().Update("teams", dbx.Params{"approximateTotalAttachmentsSize": 9}, dbx.HashExp{"id": empty.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := files.UpdateTeamAttachmentsSize(app, empty.Id); err != nil {
		t.Fatal(err)
	}
	if got := get(empty.Id).GetInt("approximateTotalAttachmentsSize"); got != 9 {
		t.Fatalf("size %d, want 9", got)
	}
}
