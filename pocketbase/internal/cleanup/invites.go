package cleanup

import (
	"context"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/records"
)

// SendInviteReminders is InviteReminderTask: each user invited between two
// and three days ago who has not signed in yet gets InviteReminderEmail once,
// if whoever invited them and their workspace still exist. The reminder is
// counted in the user's inviteReminderSent flag, in the transaction that
// schedules the email. It returns how many users it reminded; their emails
// are queued only when email is configured.
func SendInviteReminders(ctx context.Context, app core.App, cfg auth.Config, now time.Time) (int, error) {
	var ids []string
	err := app.DB().Select("id").From("users").
		Where(dbx.NewExp("[[lastActiveAt]] = '' AND [[deletedAt]] = '' AND [[invitedById]] != '' AND [[createdAt]] > {:from} AND [[createdAt]] < {:to}",
			dbx.Params{"from": dateTime(now.AddDate(0, 0, -3)), "to": dateTime(now.AddDate(0, 0, -2))})).
		Column(&ids)
	if err != nil {
		return 0, err
	}

	sent := 0
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return sent, err
		}
		var ok bool
		err := app.RunInTransaction(func(tx core.App) (err error) {
			ok, err = sendInviteReminder(tx, cfg, id)
			return err
		})
		if err != nil {
			return sent, err
		}
		if ok {
			sent++
		}
	}
	return sent, nil
}

// inviteReminderSentFlag is UserFlag.InviteReminderSent, a counter in
// users.flags.
const inviteReminderSentFlag = "inviteReminderSent"

// sendInviteReminder reminds the user id unless they were reminded already
// or their inviter or workspace is gone, and reports whether it did.
func sendInviteReminder(tx core.App, cfg auth.Config, id string) (bool, error) {
	user, err := records.FindByPk(tx, "users", id, false)
	if user == nil || err != nil {
		return false, err
	}

	// Unreadable flags count as none, as User.getFlag. The other flags are
	// written back as they were read, as User.incrementFlag.
	flags := map[string]any{}
	_ = user.UnmarshalJSONField("flags", &flags)
	if v := flags[inviteReminderSentFlag]; v != nil && v != float64(0) {
		return false, nil
	}
	inviter, err := records.FindByPk(tx, "users", user.GetString("invitedById"), false)
	if inviter == nil || err != nil {
		return false, err
	}

	// User.scope("withTeam") requires the paranoid team, so users of a
	// deleted workspace are skipped.
	team, err := records.FindByPk(tx, "teams", user.GetString("teamId"), false)
	if team == nil || err != nil {
		return false, err
	}

	err = mail.Schedule(tx, &mail.InviteReminderEmail{Invite: mail.Invite{
		Recipient:  mail.Recipient{To: user.GetString("email"), Language: user.GetString("language")},
		Name:       user.GetString("name"),
		ActorName:  inviter.GetString("name"),
		ActorEmail: inviter.GetString("email"),
		TeamName:   team.GetString("name"),
		TeamURL:    auth.TeamURL(cfg, team),
	}})
	if err != nil {
		return false, err
	}
	count, _ := flags[inviteReminderSentFlag].(float64)
	flags[inviteReminderSentFlag] = count + 1
	user.Set("flags", flags)
	if err := tx.Save(user); err != nil {
		return false, err
	}
	return true, nil
}
