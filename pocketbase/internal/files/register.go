package files

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// Register wires Outline's file storage into app, configured from the
// environment. See RegisterWithConfig.
func Register(app core.App) *Storage {
	return RegisterWithConfig(app, ConfigFromEnv())
}

// RegisterWithConfig wires Outline's file storage into app:
//
//   - the attachments.list, attachments.create, attachments.createFromUrl,
//     attachments.delete, attachments.redirect, files.create and files.get
//     endpoints;
//   - removal of an attachment's file when its record is deleted.
//
// RegisterTasks adds its background tasks.
//
// It returns the Storage so other ported features (exports, imports, avatars)
// can store files by key.
func RegisterWithConfig(app core.App, cfg Config) *Storage {
	cfg.WithDefaults()
	storage := NewStorage(app, cfg.KeyPrefix)
	h := &handlers{app: app, cfg: cfg, storage: storage}

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if cfg.SecretKey == "" {
			se.App.Logger().Warn("SECRET_KEY is not set: attachment uploads and signed downloads will fail")
		}
		if env.Get("AWS_S3_UPLOAD_METHOD") == "put" {
			se.App.Logger().Warn(`AWS_S3_UPLOAD_METHOD="put" is not supported with PocketBase storage; uploads use "post"`)
		}
		// The web client reads the CSRF token from this cookie and sends it
		// with every change it makes through a session cookie.
		api.BindCSRFToken(se.Router, cfg.SecretKey)
		h.bind(se.Router)
		return se.Next()
	})

	app.OnRecordAfterDeleteSuccess(attachmentsCollection).BindFunc(func(e *core.RecordEvent) error {
		key := e.Record.GetString("key")
		if err := storage.Delete(key); err != nil && !errors.Is(err, ErrInvalidKey) {
			e.App.Logger().Warn("Failed to delete attachment file", "key", key, "error", err)
		}
		return e.Next()
	})

	return storage
}

// DeleteAttachmentTask is the Node task that deletes an attachment and its
// file, scheduled with DeleteAttachmentProps.
const DeleteAttachmentTask = "DeleteAttachmentTask"

// DeleteAttachmentProps is DeleteAttachmentTask's payload.
type DeleteAttachmentProps struct {
	TeamID       string `json:"teamId"`
	AttachmentID string `json:"attachmentId"`
}

// RegisterTasks registers DeleteAttachmentTask; CleanupExpiredAttachmentsTask,
// which deletes expired attachments (imports expire after 24 hours) every
// hour; and UpdateTeamsAttachmentsSizeTask with UpdateTeamAttachmentsSizeTask,
// which recount teams' attachment storage daily.
func RegisterTasks(q *jobs.Queue) {
	jobs.Define(q, DeleteAttachmentTask, jobs.TaskOptions{Priority: jobs.PriorityBackground},
		func(_ context.Context, app core.App, props DeleteAttachmentProps) error {
			return DeleteAttachment(app, props)
		})

	// 1000 per run, as the cron job this replaces.
	q.Cron("CleanupExpiredAttachmentsTask", jobs.Hourly, 1000,
		func(_ context.Context, app core.App, props jobs.CronProps) error {
			n, err := DeleteExpiredAttachments(app, time.Now(), props.Limit)
			if n > 0 {
				app.Logger().Info("Deleted expired attachments", "deleted", n)
			}
			return err
		})

	// Recount the storage of teams that uploaded files in the last day.
	q.Cron("UpdateTeamsAttachmentsSizeTask", jobs.Daily, 0, func(_ context.Context, app core.App, _ jobs.CronProps) error {
		return ScheduleTeamAttachmentsSizes(app, q, time.Now())
	})
	jobs.Define(q, UpdateTeamAttachmentsSizeTask, jobs.TaskOptions{MaxAttempts: 1, Priority: jobs.PriorityBackground},
		func(_ context.Context, app core.App, props UpdateTeamAttachmentsSizeProps) error {
			return UpdateTeamAttachmentsSize(app, props.TeamID)
		})
}

// DeleteAttachment deletes the team's attachment and its file, if it still
// exists and is not the avatar of the team or one of its users.
//
// Unlike Node, the avatar check runs when the job does: an avatar that was
// replaced and then restored, or written back by a stale save, before the
// job ran is still shown, so it is kept.
func DeleteAttachment(app core.App, props DeleteAttachmentProps) error {
	rec, err := app.FindFirstRecordByFilter(attachmentsCollection, "id = {:id} && teamId = {:team}",
		dbx.Params{"id": props.AttachmentID, "team": props.TeamID})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if inUse, err := isAvatar(app, props.TeamID, rec.Id); err != nil || inUse {
		return err
	}
	return app.Delete(rec)
}

// isAvatar reports whether the avatarUrl of the team teamID, or of one of its
// users, points at the attachment id.
func isAvatar(app core.App, teamID, id string) (bool, error) {
	n, err := app.CountRecords("teams", dbx.HashExp{"id": teamID}, dbx.Like("avatarUrl", id))
	if err != nil || n > 0 {
		return n > 0, err
	}
	n, err = app.CountRecords("users", dbx.HashExp{"teamId": teamID}, dbx.Like("avatarUrl", id))
	return n > 0, err
}

// DeleteExpiredAttachments deletes up to limit attachments whose expiresAt is
// before now, along with their files, and returns how many it deleted.
func DeleteExpiredAttachments(app core.App, now time.Time, limit int) (int, error) {
	cutoff, err := types.ParseDateTime(now)
	if err != nil {
		return 0, err
	}
	var expired []*core.Record
	err = app.RecordQuery(attachmentsCollection).
		AndWhere(dbx.NewExp("[[expiresAt]] != '' AND [[expiresAt]] < {:now}", dbx.Params{"now": cutoff.String()})).
		Limit(int64(limit)).
		All(&expired)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, rec := range expired {
		if err := app.Delete(rec); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}
