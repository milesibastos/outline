// Package avatars copies the avatars of users and workspaces that sign-in
// providers host into Outline's file storage: AvatarProcessor,
// UploadUserAvatarTask and UploadTeamAvatarTask of server/queues. The copy
// runs as its own task, retried on failure, as it calls third parties.
package avatars

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/userauth"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Task names, as the Node classes.
const (
	UploadUserAvatarTask = "UploadUserAvatarTask"
	UploadTeamAvatarTask = "UploadTeamAvatarTask"
)

// UserProps is UploadUserAvatarTask's payload.
type UserProps struct {
	UserID string `json:"userId"`

	// AvatarURL is the avatar's URL at the sign-in provider.
	AvatarURL string `json:"avatarUrl"`

	// UserAuthenticationID, when set, is the user's sign-in whose access
	// token authorizes the download, for providers that require one.
	UserAuthenticationID string `json:"userAuthenticationId,omitempty"`
}

// TeamProps is UploadTeamAvatarTask's payload.
type TeamProps struct {
	TeamID    string `json:"teamId"`
	AvatarURL string `json:"avatarUrl"`
}

// Register registers AvatarProcessor and the two upload tasks on q. They
// store files with storage, under cfg's limits and download client.
func Register(q *jobs.Queue, cfg files.Config, storage *files.Storage) {
	// Defaults once, so every copy shares one download client and its
	// connection pool.
	cfg.WithDefaults()
	u := &uploader{cfg: cfg, storage: storage}
	opts := jobs.TaskOptions{MaxAttempts: 3}
	jobs.Define(q, UploadUserAvatarTask, opts, u.uploadUserAvatar)
	jobs.Define(q, UploadTeamAvatarTask, opts, u.uploadTeamAvatar)

	q.Processor("AvatarProcessor", []string{"users.create", "teams.create"},
		func(_ context.Context, app core.App, ev events.Event) error {
			collection, id, task := "teams", ev.TeamID, UploadTeamAvatarTask
			if ev.Name == "users.create" {
				collection, id, task = "users", ev.UserID, UploadUserAvatarTask
			}

			// The user or team may have been deleted before this runs.
			rec, err := records.FindByPk(app, collection, id, false)
			if rec == nil || err != nil || rec.GetString("avatarUrl") == "" {
				return err
			}
			if task == UploadUserAvatarTask {
				return q.Enqueue(app, task, UserProps{UserID: rec.Id, AvatarURL: rec.GetString("avatarUrl")})
			}
			return q.Enqueue(app, task, TeamProps{TeamID: rec.Id, AvatarURL: rec.GetString("avatarUrl")})
		})
}

type uploader struct {
	cfg     files.Config
	storage *files.Storage
}

// uploadUserAvatar is UploadUserAvatarTask: it copies the avatar into file
// storage, named by the hash of its URL, and points the user at the copy.
// An avatar already copied from the same URL is not copied again.
func (u *uploader) uploadUserAvatar(ctx context.Context, app core.App, p UserProps) error {
	user, err := mustFind(app, "users", p.UserID)
	if err != nil {
		return err
	}
	hash := security.SHA256(p.AvatarURL)

	// Old canonical storage URLs carry the hash in their path, redirect
	// URLs in their attachment's key.
	current := user.GetString("avatarUrl")
	if strings.Contains(current, hash) {
		return nil
	}
	if id := files.RedirectID(current); id != "" {
		existing, err := app.FindRecordById("attachments", id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if existing != nil && strings.HasSuffix(existing.GetString("key"), "/"+hash) {
			return nil
		}
	}

	var header http.Header
	if p.UserAuthenticationID != "" {
		// Only a sign-in of this user may authorize the download.
		authn, err := app.FindFirstRecordByFilter("user_authentications", "id = {:id} && userId = {:user}",
			dbx.Params{"id": p.UserAuthenticationID, "user": user.Id})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if authn == nil {
			return nil
		}
		accessToken, err := userauth.AccessToken(authn, u.cfg.SecretKey)
		if accessToken == "" || err != nil {
			return err
		}
		header = http.Header{"Authorization": {"Bearer " + accessToken}}
	}

	return u.copy(ctx, app, user, user, hash, p.AvatarURL, header)
}

// uploadTeamAvatar is UploadTeamAvatarTask: it copies the workspace's
// avatar into file storage, as an attachment of one of its users, and
// points the workspace at the copy.
func (u *uploader) uploadTeamAvatar(ctx context.Context, app core.App, p TeamProps) error {
	team, err := mustFind(app, "teams", p.TeamID)
	if err != nil {
		return err
	}
	var owner core.Record
	err = app.RecordQuery("users").
		AndWhere(dbx.HashExp{"teamId": team.Id, "deletedAt": ""}).
		OrderBy("createdAt ASC").Limit(1).One(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return u.copy(ctx, app, &owner, team, "avatar", p.AvatarURL, nil)
}

// copy stores the image at url, downloaded with header, as an avatar
// attachment of owner named name, and sets target's avatarUrl to it. A file
// that could not be copied changes nothing, and neither does a copy whose
// target was deleted, or given another avatar, during the download: that
// copy is deleted.
func (u *uploader) copy(ctx context.Context, app core.App, owner, target *core.Record, name, url string, header http.Header) error {
	previous := target.GetString("avatarUrl")
	actor := &files.Actor{ID: owner.Id, TeamID: owner.GetString("teamId")}
	attachment, err := files.NewCreator(app, u.cfg, u.storage).CreateFromURL(ctx, actor, name, url, files.PresetAvatar, header)
	if attachment == nil || err != nil {
		return err
	}

	// The download took a while and a save writes every field, so the
	// target is reloaded in the save's transaction rather than write back
	// what changed meanwhile.
	saved := false
	err = app.RunInTransaction(func(tx core.App) error {
		fresh, err := records.FindByPk(tx, target.Collection().Name, target.Id, false)
		if err != nil {
			return err
		}

		// A deleted user has had its avatar removed, and an avatar set
		// meanwhile is newer than this copy.
		if fresh == nil || fresh.GetString("avatarUrl") != previous {
			return nil
		}
		fresh.Set("avatarUrl", files.RedirectURL(attachment.Id))
		if err := tx.WithContext(ctx).Save(fresh); err != nil {
			return err
		}
		saved = true
		return nil
	})
	if saved && err == nil {
		return nil
	}

	// Nothing points at the copy, so it would never be deleted.
	props := files.DeleteAttachmentProps{TeamID: attachment.GetString("teamId"), AttachmentID: attachment.Id}
	if delErr := files.DeleteAttachment(app, props); delErr != nil {
		app.Logger().Warn("Failed to delete an unused avatar copy", "attachmentId", attachment.Id, "error", delErr)
	}
	return err
}

// mustFind is findByPk with rejectOnEmpty: a missing or deleted record
// fails the task, so it is retried.
func mustFind(app core.App, collection, id string) (*core.Record, error) {
	rec, err := records.FindByPk(app, collection, id, false)
	if err == nil && rec == nil {
		err = fmt.Errorf("%s %s not found", collection, id)
	}
	return rec, err
}
