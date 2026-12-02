// Package avatars copies the avatars of users and workspaces that sign-in
// providers host into Outline's file storage: AvatarProcessor,
// UploadUserAvatarTask and UploadTeamAvatarTask of server/queues. The copy
// runs as its own task, retried on failure, as it calls third parties.
package avatars

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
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
	u := &uploader{cfg: cfg, storage: storage}
	opts := jobs.TaskOptions{MaxAttempts: 3}
	userTask := jobs.Define(q, UploadUserAvatarTask, opts, u.uploadUserAvatar)
	teamTask := jobs.Define(q, UploadTeamAvatarTask, opts, u.uploadTeamAvatar)

	q.Processor("AvatarProcessor", []string{"users.create", "teams.create"},
		func(_ context.Context, app core.App, ev events.Event) error {
			// The user or team may have been deleted before this runs.
			if ev.Name == "users.create" {
				user, err := records.FindByPk(app, "users", ev.UserID, false)
				if user == nil || err != nil || user.GetString("avatarUrl") == "" {
					return err
				}
				return userTask.Schedule(app, UserProps{UserID: user.Id, AvatarURL: user.GetString("avatarUrl")})
			}
			team, err := records.FindByPk(app, "teams", ev.TeamID, false)
			if team == nil || err != nil || team.GetString("avatarUrl") == "" {
				return err
			}
			return teamTask.Schedule(app, TeamProps{TeamID: team.Id, AvatarURL: team.GetString("avatarUrl")})
		})
}

type uploader struct {
	cfg     files.Config
	storage *files.Storage
}

// redirectID finds the attachment of an avatar URL that is an
// attachments.redirect link.
var redirectID = regexp.MustCompile(`attachments\.redirect\?id=([^&]+)`)

// uploadUserAvatar is UploadUserAvatarTask: it copies the avatar into file
// storage, named by the hash of its URL, and points the user at the copy.
// An avatar already copied from the same URL is not copied again.
func (u *uploader) uploadUserAvatar(ctx context.Context, app core.App, p UserProps) error {
	user, err := mustFind(app, "users", p.UserID)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(p.AvatarURL))
	hash := hex.EncodeToString(sum[:])

	// Old canonical storage URLs carry the hash in their path, redirect
	// URLs in their attachment's key.
	current := user.GetString("avatarUrl")
	if strings.Contains(current, hash) {
		return nil
	}
	if m := redirectID.FindStringSubmatch(current); m != nil {
		existing, err := app.FindRecordById("attachments", m[1])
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
		if authn == nil || authn.GetString("accessToken") == "" {
			return nil
		}
		header = http.Header{"Authorization": {"Bearer " + authn.GetString("accessToken")}}
	}

	return u.copy(ctx, app, user, user, files.FromURL{Name: hash, URL: p.AvatarURL, Preset: files.PresetAvatar, Header: header})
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
	return u.copy(ctx, app, &owner, team, files.FromURL{Name: "avatar", URL: p.AvatarURL, Preset: files.PresetAvatar})
}

// copy stores the file at in.URL as an attachment of owner and sets
// target's avatarUrl to it. A file that could not be copied changes
// nothing.
func (u *uploader) copy(ctx context.Context, app core.App, owner, target *core.Record, in files.FromURL) error {
	actor := &files.Actor{ID: owner.Id, TeamID: owner.GetString("teamId")}
	attachment, err := files.CreateFromURL(ctx, app, u.cfg, u.storage, actor, in)
	if attachment == nil || err != nil {
		return err
	}

	// The download took a while and a save writes every field, so the
	// target is reloaded in the save's transaction rather than write back
	// what changed meanwhile.
	return app.RunInTransaction(func(tx core.App) error {
		fresh, err := tx.FindRecordById(target.Collection(), target.Id)
		if err != nil {
			return err
		}
		fresh.Set("avatarUrl", files.RedirectURL(attachment.Id))
		return tx.SaveWithContext(ctx, fresh)
	})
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
