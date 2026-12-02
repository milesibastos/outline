package cleanup

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
)

// inviteReminderSentFlag is UserFlag.InviteReminderSent, a counter in
// users.flags.
const inviteReminderSentFlag = "inviteReminderSent"

// SendInviteReminders is InviteReminderTask: each user invited between two
// and three days ago who has not signed in yet gets InviteReminderEmail once,
// if whoever invited them still exists. The reminder is counted in the user's
// inviteReminderSent flag, in the transaction that schedules the email. It
// returns how many reminders it scheduled.
func SendInviteReminders(ctx context.Context, app core.App, cfg auth.Config, now time.Time) (int, error) {
	var ids []string
	err := app.DB().Select("id").From("users").
		Where(dbx.NewExp("[[lastActiveAt]] = '' AND [[deletedAt]] = '' AND [[createdAt]] > {:from} AND [[createdAt]] < {:to}",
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
		err := app.RunInTransaction(func(tx core.App) error {
			ok, err := sendInviteReminder(tx, cfg, id)
			if ok {
				sent++
			}
			return err
		})
		if err != nil {
			return sent, err
		}
	}
	return sent, nil
}

// sendInviteReminder reminds the user id unless they were reminded already
// or their inviter is gone, and reports whether it did.
func sendInviteReminder(tx core.App, cfg auth.Config, id string) (bool, error) {
	user, err := findLive(tx, "users", id)
	if user == nil || err != nil || user.GetString("invitedById") == "" {
		return false, err
	}
	flags := map[string]int{}
	if err := user.UnmarshalJSONField("flags", &flags); err != nil {
		return false, err
	}
	if flags[inviteReminderSentFlag] != 0 {
		return false, nil
	}
	inviter, err := findLive(tx, "users", user.GetString("invitedById"))
	if inviter == nil || err != nil {
		return false, err
	}
	team, err := tx.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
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
	flags[inviteReminderSentFlag]++
	user.Set("flags", flags)
	return true, tx.Save(user)
}

// findLive returns the record of collection with id, or nil when there is
// none or it is deleted, as Sequelize's paranoid findByPk.
func findLive(app core.App, collection, id string) (*core.Record, error) {
	rec, err := app.FindRecordById(collection, id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && rec.GetString("deletedAt") != "") {
		return nil, nil
	}
	return rec, err
}
