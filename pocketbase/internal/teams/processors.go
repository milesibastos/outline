package teams

import (
	"context"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/records"
)

// RegisterTasks registers ApiKeyCleanupProcessor on q.
func RegisterTasks(q *jobs.Queue) {
	// Not ProcessorIf: the published event holds the changed preferences as
	// raw JSON, and processors get them decoded from the job's payload.
	q.Processor("ApiKeyCleanupProcessor", []string{"teams.update"},
		func(_ context.Context, app core.App, ev events.Event) error {
			if !apiKeysTurnedOff(ev) {
				return nil
			}
			n, err := deleteMemberAPIKeys(app, ev.TeamID)
			if n > 0 {
				app.Logger().Info("Deleted API keys for non-admin users", "teamId", ev.TeamID, "count", n)
			}
			return err
		})
}

// apiKeysTurnedOff reports whether a teams.update event turned off the
// preference that lets members create API keys.
func apiKeysTurnedOff(ev events.Event) bool {
	if ev.Changes == nil {
		return false
	}
	prefs, _ := ev.Changes.Attributes["preferences"].(map[string]any)
	allowed, ok := prefs["membersCanCreateApiKey"].(bool)
	return ok && !allowed
}

// deleteMemberAPIKeys is ApiKeyCleanupProcessor: once members may no longer
// create API keys, the keys of the team's users who are not admins stop
// being valid, so they are deleted (soft, as ApiKey is paranoid). It
// returns how many it deleted.
func deleteMemberAPIKeys(app core.App, teamID string) (int64, error) {
	return records.SoftDelete(app, "apiKeys", dbx.NewExp(
		"[[userId]] IN (SELECT [[id]] FROM {{users}} WHERE [[teamId]] = {:team} AND [[role]] != {:admin} AND [[deletedAt]] = '')",
		dbx.Params{"team": teamID, "admin": policy.RoleAdmin}))
}
