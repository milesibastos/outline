package integrations

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// Uninstaller is a plugin's uninstall hook (Hook.Uninstall), which revokes
// what the plugin set up for an integration with the service, such as an
// app installation. It runs before the integration is destroyed.
type Uninstaller func(ctx context.Context, app core.App, integration *core.Record) error

// RegisterTasks registers IntegrationDeletedProcessor: integrations.delete
// only marks an integration deleted, and the processor then runs the
// plugins' uninstall hooks and destroys it with its authentication, so the
// service's tokens are not kept.
func RegisterTasks(q *jobs.Queue, uninstall ...Uninstaller) {
	q.Processor("IntegrationDeletedProcessor", []string{"integrations.delete"}, func(ctx context.Context, app core.App, ev events.Event) error {
		rec, err := app.FindRecordById(Collection, ev.ModelID)
		if errors.Is(err, sql.ErrNoRows) {
			// Already destroyed.
			return nil
		}
		if err != nil {
			return err
		}
		for _, hook := range uninstall {
			if err := hook(ctx, app, rec); err != nil {
				return err
			}
		}
		return destroy(app, rec)
	})
}

// destroy deletes an integration and its authentication for good, as
// integration.destroy({ force: true }) does with the
// destoryIntegrationAuthentications hook. It writes no audit event.
func destroy(app core.App, integration *core.Record) error {
	return app.RunInTransaction(func(tx core.App) error {
		if err := tx.Delete(integration); err != nil {
			return err
		}
		id := integration.GetString("authenticationId")
		if id == "" {
			return nil
		}
		authn, err := tx.FindRecordById(AuthenticationsCollection, id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return tx.Delete(authn)
	})
}
