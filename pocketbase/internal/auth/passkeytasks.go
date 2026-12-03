package auth

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/records"
)

// RegisterTasks registers the passkeys plugin's PasskeyCreatedProcessor on
// q: the user is emailed when a passkey is added to their account.
func RegisterTasks(q *jobs.Queue, cfg Config) {
	q.Processor("PasskeyCreatedProcessor", []string{"passkeys.create"}, func(_ context.Context, app core.App, ev events.Event) error {
		return passkeyCreated(app, cfg, ev)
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
