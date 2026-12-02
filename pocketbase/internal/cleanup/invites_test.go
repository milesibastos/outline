package cleanup_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
)

// --- InviteReminderTask.test.ts -----------------------------------------------

// enableEmail turns SMTP on and registers EmailTask, so scheduled emails are
// queued.
func (f *fixture) enableEmail(t *testing.T) {
	t.Helper()
	settings := f.app.Settings()
	settings.SMTP.Enabled = true
	settings.SMTP.Host = "smtp.example.com"
	settings.SMTP.Port = 587
	if err := f.app.Save(settings); err != nil {
		t.Fatal(err)
	}
	mail.Register(f.app, jobs.New(f.app, jobs.Config{}))
}

// invite creates a user inviter invited at, who has not signed in.
func (f *fixture) invite(t *testing.T, inviter *core.Record, email string, at time.Time) *core.Record {
	t.Helper()
	return f.createdAt(t, "users", at, map[string]any{
		"name": email, "email": email, "teamId": f.team.Id, "role": "member", "invitedById": inviter.Id,
	})
}

// reminders returns the payloads of the queued invite reminders.
func (f *fixture) reminders(t *testing.T) []string {
	t.Helper()
	var payloads []string
	err := f.app.DB().Select("payload").From("_jobs").
		Where(dbx.HashExp{"name": "EmailTask"}).
		AndWhere(dbx.Like("payload", "InviteReminderEmail")).
		Column(&payloads)
	if err != nil {
		t.Fatal(err)
	}
	return payloads
}

func (f *fixture) sendInviteReminders(t *testing.T) int {
	t.Helper()
	n, err := cleanup.SendInviteReminders(context.Background(), f.app, auth.Config{URL: "https://docs.example.com"}, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSendInviteReminders(t *testing.T) {
	t.Run("should send reminder emails", func(t *testing.T) {
		f := setup(t)
		f.enableEmail(t)
		f.invite(t, f.admin, "old@example.com", f.ago(84*time.Hour))
		f.invite(t, f.admin, "new@example.com", f.now)
		due := f.invite(t, f.admin, "due@example.com", f.ago(60*time.Hour))

		// Running twice sends the email only once.
		if n := f.sendInviteReminders(t); n != 1 {
			t.Fatalf("sent %d", n)
		}
		if n := f.sendInviteReminders(t); n != 0 {
			t.Fatalf("sent %d again", n)
		}

		reminders := f.reminders(t)
		if len(reminders) != 1 {
			t.Fatalf("%d reminders queued", len(reminders))
		}
		for _, want := range []string{`"due@example.com"`, `"teamUrl":"https://docs.example.com"`, `"actorEmail":"admin@example.com"`} {
			if !strings.Contains(reminders[0], want) {
				t.Errorf("reminder %s lacks %s", reminders[0], want)
			}
		}
		if got := f.get(t, "users", due.Id).GetString("flags"); !strings.Contains(got, `"inviteReminderSent":1`) {
			t.Fatalf("flags %s", got)
		}
	})

	t.Run("skips users who signed in, were deleted or whose inviter is gone", func(t *testing.T) {
		f := setup(t)
		f.enableEmail(t)
		active := f.invite(t, f.admin, "active@example.com", f.ago(60*time.Hour))
		f.set(t, active, dbx.Params{"lastActiveAt": f.now})
		deleted := f.invite(t, f.admin, "deleted@example.com", f.ago(60*time.Hour))
		f.set(t, deleted, dbx.Params{"deletedAt": f.now})
		gone := f.save(t, "users", map[string]any{"name": "Gone", "email": "gone@example.com", "teamId": f.team.Id, "role": "admin"})
		f.set(t, gone, dbx.Params{"deletedAt": f.now})
		f.invite(t, gone, "orphan@example.com", f.ago(60*time.Hour))

		if n := f.sendInviteReminders(t); n != 0 || len(f.reminders(t)) != 0 {
			t.Fatalf("sent %d", n)
		}
	})
}
