package cleanup

import (
	"context"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/records"
)

// CleanupDemotedUserTask is the Node task that stops a suspended or demoted
// user from exporting data. Schedule it with CleanupDemotedUserProps and the
// user id as the job key (its jobId in Outline).
const CleanupDemotedUserTask = "CleanupDemotedUserTask"

// CleanupDemotedUserProps is CleanupDemotedUserTask's payload.
type CleanupDemotedUserProps struct {
	UserID string `json:"userId"`
}

// CleanupDemotedUser is CleanupDemotedUserTask: when the user may no longer
// create webhook subscriptions, the ones they created are disabled, and
// when they may no longer create API keys, their keys are deleted (soft, as
// ApiKey is paranoid). A missing or deleted user is ignored, as Outline's
// paranoid findByPk does not find them.
func CleanupDemotedUser(ctx context.Context, app core.App, userID string) error {
	user, err := records.FindByPk(app, "users", userID, false)
	if user == nil || err != nil {
		return err
	}

	// FindByPk reads userID as Outline does, so the queries below use the
	// id it found.
	userID = user.Id
	actor, err := policy.ActorFor(app, user)
	if err != nil {
		return err
	}

	return app.RunInTransaction(func(tx core.App) error {
		if !policy.CanCreateWebhookSubscription(actor) {
			n, err := setAll(ctx, tx, "webhook_subscriptions",
				dbx.HashExp{"createdById": userID, "enabled": true, "deletedAt": ""}, "enabled", false)
			if err != nil {
				return err
			}
			if n > 0 {
				app.Logger().Info("Disabled webhooks of a demoted user", "userId", userID, "count", n)
			}
		}
		if !policy.CanCreateAPIKey(actor) {
			n, err := setAll(ctx, tx, "apiKeys", dbx.HashExp{"userId": userID, "deletedAt": ""}, "deletedAt", types.NowDateTime())
			if err != nil {
				return err
			}
			if n > 0 {
				app.Logger().Info("Deleted API keys of a demoted user", "userId", userID, "count", n)
			}
		}
		return nil
	})
}

// setAll sets field to value on the records of collection that match where,
// saving each so that their hooks run, and returns how many it changed.
func setAll(ctx context.Context, app core.App, collection string, where dbx.Expression, field string, value any) (int, error) {
	var recs []*core.Record
	if err := app.RecordQuery(collection).AndWhere(where).All(&recs); err != nil {
		return 0, err
	}
	for _, r := range recs {
		r.Set(field, value)
		if err := app.WithContext(ctx).SaveNoValidate(r); err != nil {
			return 0, err
		}
	}
	return len(recs), nil
}
