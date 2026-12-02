package auth

import (
	"context"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Queue records the events of sign-ins and queues the tasks they schedule:
// the app's job queue (internal/jobs).
type Queue interface {
	events.Publisher
	Enqueue(app core.App, task string, props any) error
}

// uploadUserAvatarTask copies a provider's avatar into file storage
// (internal/avatars, which depends on this package).
const uploadUserAvatarTask = "UploadUserAvatarTask"

// flagAvatarUpdated is UserFlag.AvatarUpdated: the user chose their own
// avatar, so sign-ins no longer copy the provider's.
const flagAvatarUpdated = "avatarUpdated"

// signIn is what a sign-in did, for the events and tasks it schedules.
type signIn struct {
	user, team *core.Record
	ip         string
	// service names the sign-in method, eg "google" or "email".
	service string
	// newTeam and newUser are set when the sign-in created them. invite is
	// set when it was an invited user's first sign-in.
	newTeam, newUser, invite bool
	// avatarURL is the provider's avatar of an existing user, to copy.
	avatarURL string
}

// record schedules the work of a sign-in in its transaction, as
// accountProvisioner and signIn do: the teams.create and users.create
// events of what it created (Team.createWithCtx, User.createWithCtx), the
// avatar copy of an existing user, users.invite_accepted with the inviter's
// InviteAcceptedEmail, and users.signin. Without a Queue only the email is
// scheduled.
func (cfg Config) record(tx core.App, s signIn) error {
	if s.invite {
		if err := cfg.scheduleInviteAccepted(tx, s); err != nil {
			return err
		}
	}
	q := cfg.Queue
	if q == nil {
		return nil
	}

	// Event.create in accountProvisioner and signIn: the user acts.
	asUser := reqctx.WithActor(context.Background(), reqctx.Actor{UserID: s.user.Id, TeamID: s.team.Id, AuthType: AuthTypeApp, IP: s.ip})
	// Team.createWithCtx in teamProvisioner runs with no user yet.
	anonymous := reqctx.WithActor(context.Background(), reqctx.Actor{IP: s.ip})
	type event struct {
		when bool
		ctx  context.Context
		rec  *core.Record
		name string
		data map[string]any
	}
	for _, ev := range []event{
		{s.newTeam, anonymous, s.team, "create", nil},
		{s.newUser, anonymous, s.user, "create", nil},
		{s.invite, asUser, s.user, "invite_accepted", nil},
		{true, asUser, s.user, "signin", map[string]any{"name": s.user.GetString("name"), "service": s.service}},
	} {
		if !ev.when {
			continue
		}
		ctx := reqctx.WithEvent(ev.ctx, reqctx.EventOptions{Data: ev.data})
		if err := events.Record(ctx, tx, q, ev.rec, ev.name, nil); err != nil {
			return err
		}
	}

	if s.avatarURL != "" && !userFlag(s.user, flagAvatarUpdated) {
		return q.Enqueue(tx, uploadUserAvatarTask, map[string]any{"userId": s.user.Id, "avatarUrl": s.avatarURL})
	}
	return nil
}

// scheduleInviteAccepted tells whoever invited the user that they signed in.
func (cfg Config) scheduleInviteAccepted(tx core.App, s signIn) error {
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

// userFlag is User.getFlag: whether the user's flag is set.
func userFlag(user *core.Record, flag string) bool {
	var flags map[string]int
	_ = user.UnmarshalJSONField("flags", &flags)
	return flags[flag] > 0
}
