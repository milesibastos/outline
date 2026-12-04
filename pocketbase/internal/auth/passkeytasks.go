package auth

import (
	"context"
	"database/sql"
	"errors"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/records"
)

// RegisterTasks registers the tasks of sign-in on q: the passkeys plugin's
// PasskeyCreatedProcessor, which emails the user when a passkey is added to
// their account, and ValidateSSOAccessTask (sso.go). cfg also tells whether
// Outline is cloud hosted, which picks the Azure token endpoint.
func RegisterTasks(q *jobs.Queue, cfg Config) {
	q.Processor("PasskeyCreatedProcessor", []string{"passkeys.create"}, func(_ context.Context, app core.App, ev events.Event) error {
		return passkeyCreated(app, cfg, ev)
	})
	jobs.Define(q, ValidateSSOAccessTask, jobs.TaskOptions{MaxAttempts: 2, Priority: jobs.PriorityBackground},
		func(ctx context.Context, app core.App, p ValidateSSOAccessProps) error {
			return ValidateSSOAccess(ctx, app, cfg, q, p.UserID)
		})
}

// passkeyCreated is PasskeyCreatedProcessor.perform.
func passkeyCreated(app core.App, cfg Config, ev events.Event) error {
	passkey, err := app.FindRecordById(passkeysCollection, ev.ModelID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	// User.scope("withTeam"): a user that is not deleted, of a team that is
	// not deleted.
	user, err := records.FindByPk(app, "users", ev.UserID, false)
	if err != nil || user == nil {
		return err
	}
	team, err := records.FindByPk(app, "teams", user.GetString("teamId"), false)
	if err != nil || team == nil {
		return err
	}
	return mail.Schedule(app, &mail.PasskeyCreatedEmail{
		Recipient:   mail.Recipient{To: user.GetString("email"), Language: user.GetString("language")},
		UserID:      user.Id,
		PasskeyID:   passkey.Id,
		PasskeyName: passkey.GetString("name"),
		TeamURL:     TeamURL(cfg, team),
	})
}
