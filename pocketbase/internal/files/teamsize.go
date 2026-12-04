package files

import (
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// UpdateTeamAttachmentsSizeTask is the Node task that recounts one team's
// attachment storage, scheduled with UpdateTeamAttachmentsSizeProps.
const UpdateTeamAttachmentsSizeTask = "UpdateTeamAttachmentsSizeTask"

// UpdateTeamAttachmentsSizeProps is UpdateTeamAttachmentsSizeTask's payload.
type UpdateTeamAttachmentsSizeProps struct {
	TeamID string `json:"teamId"`
}

// ScheduleTeamAttachmentsSizes is UpdateTeamsAttachmentsSizeTask: it
// schedules UpdateTeamAttachmentsSizeTask for every team that uploaded an
// attachment in the day before now, at most once per team at a time.
func ScheduleTeamAttachmentsSizes(app core.App, q *jobs.Queue, now time.Time) error {
	since, err := types.ParseDateTime(now.AddDate(0, 0, -1))
	if err != nil {
		return err
	}
	var teamIDs []string
	err = app.DB().Select("teamId").Distinct(true).From(attachmentsCollection).
		Where(dbx.NewExp("[[createdAt]] > {:since}", dbx.Params{"since": since.String()})).
		OrderBy("teamId").
		Column(&teamIDs)
	if err != nil {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		for _, id := range teamIDs {
			err := q.EnqueueWith(tx, UpdateTeamAttachmentsSizeTask, UpdateTeamAttachmentsSizeProps{TeamID: id}, jobs.Options{Key: id})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateTeamAttachmentsSize is UpdateTeamAttachmentsSizeTask: it stores the
// total size of the team's attachments as its
// approximateTotalAttachmentsSize. A team without attachments is left as
// it is.
func UpdateTeamAttachmentsSize(app core.App, teamID string) error {
	var size int64
	err := app.DB().Select("COALESCE(SUM([[size]]), 0)").From(attachmentsCollection).
		Where(dbx.HashExp{"teamId": teamID}).
		Row(&size)
	if err != nil || size == 0 {
		return err
	}
	_, err = app.NonconcurrentDB().Update("teams", dbx.Params{"approximateTotalAttachmentsSize": size},
		dbx.HashExp{"id": teamID}).Execute()
	return err
}
