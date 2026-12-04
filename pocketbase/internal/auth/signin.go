package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Queue records the events of sign-ins and queues the tasks they schedule:
// the app's job queue (internal/jobs).
type Queue interface {
	events.Publisher
	EnqueueWith(app core.App, task string, props any, opts jobs.Options) error
}

// uploadUserAvatarTask copies a provider's avatar into file storage. It is
// registered by internal/avatars, which this package cannot import.
const uploadUserAvatarTask = "UploadUserAvatarTask"

// flagAvatarUpdated is UserFlag.AvatarUpdated: the user chose their own
// avatar, so sign-ins no longer copy the provider's.
const flagAvatarUpdated = "avatarUpdated"

// signIn is what a sign-in did, for the events it records.
type signIn struct {
	user, team *core.Record
	ip         string

	// service names the sign-in method, eg "google" or "email".
	service string

	// newTeam and newUser are set when the sign-in created them. invite is
	// set when it was an invited user's first sign-in.
	newTeam, newUser, invite bool
}

// record does in the sign-in's transaction what accountProvisioner and
// signIn record: the teams.create and users.create events of what it
// created (Team.createWithCtx, User.createWithCtx), users.invite_accepted
// with the inviter's InviteAcceptedEmail, and users.signin. Without a
// publisher only the email is scheduled.
func (cfg Config) record(tx core.App, pub events.Publisher, s signIn) error {
	if s.invite {
		if err := cfg.scheduleInviteAccepted(tx, s); err != nil {
			return err
		}
	}
	if pub == nil {
		return nil
	}
	emit := func(actor reqctx.Actor, rec *core.Record, name string, data map[string]any) error {
		ctx := reqctx.WithEvent(reqctx.WithActor(context.Background(), actor), reqctx.EventOptions{Data: data})
		return events.Record(ctx, tx, pub, rec, name, nil)
	}

	// teamProvisioner and userProvisioner create with no user acting yet.
	anonymous := reqctx.Actor{IP: s.ip}
	if s.newTeam {
		if err := emit(anonymous, s.team, "create", nil); err != nil {
			return err
		}
	}
	if s.newUser {
		if err := emit(anonymous, s.user, "create", nil); err != nil {
			return err
		}
	}

	// The user acts in Event.create of accountProvisioner and in signIn.
	asUser := reqctx.Actor{UserID: s.user.Id, TeamID: s.team.Id, AuthType: AuthTypeApp, IP: s.ip}
	if s.invite {
		if err := emit(asUser, s.user, "invite_accepted", nil); err != nil {
			return err
		}
	}
	return emit(asUser, s.user, "signin", map[string]any{"name": s.user.GetString("name"), "service": s.service})
}

// scheduleInviteAccepted tells whoever invited the user that they signed in.
func (cfg Config) scheduleInviteAccepted(tx core.App, s signIn) error {
	if !mail.Enabled(tx) {
		return nil
	}
	inviter, err := records.FindByPk(tx, "users", s.user.GetString("invitedById"), false)
	if inviter == nil || err != nil {
		return err
	}
	return mail.Schedule(tx, &mail.InviteAcceptedEmail{
		Recipient:   mail.Recipient{To: inviter.GetString("email"), Language: inviter.GetString("language")},
		InviterID:   inviter.Id,
		InvitedName: s.user.GetString("name"),
		TeamURL:     TeamURL(cfg, s.team),
	})
}

// avatarCopyKey de-duplicates the copies of one provider avatar URL for a
// user. A sign-in with another URL is still queued while an earlier copy
// waits or runs, so the newest avatar is not dropped.
func avatarCopyKey(userID, avatarURL string) string {
	sum := sha256.Sum256([]byte(avatarURL))
	return uploadUserAvatarTask + ":" + userID + ":" + hex.EncodeToString(sum[:])
}

// userFlag is User.getFlag: whether the user's flag is set.
func userFlag(user *core.Record, flag string) bool {
	var flags map[string]int
	_ = user.UnmarshalJSONField("flags", &flags)
	return flags[flag] > 0
}

// publisherOf is q as the publisher of sign-in events, or nil when there is
// no queue. A nil Queue would otherwise make a non-nil Publisher.
func publisherOf(q Queue) events.Publisher {
	if q == nil {
		return nil
	}
	return q
}
