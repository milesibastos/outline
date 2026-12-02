package users

import (
	"context"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports the event processors of users in
// server/queues/processors: UserCreatedProcessor, UserDeletedProcessor,
// UserDemotedProcessor, UserSuspendedProcessor and UserUpdatedProcessor.

// RegisterProcessors registers the user event processors on q. cfg builds
// the workspace URLs in their emails.
func RegisterProcessors(q *jobs.Queue, cfg auth.Config) {
	q.Processor("UserCreatedProcessor", []string{"users.create", "users.invite_accepted"},
		func(_ context.Context, app core.App, ev events.Event) error {
			return sendWelcomeEmail(app, cfg, ev)
		})
	q.Processor("UserDeletedProcessor", []string{"users.delete"},
		func(ctx context.Context, app core.App, ev events.Event) error {
			return removeRelationships(ctx, app, ev.UserID, ev.TeamID)
		})
	q.Processor("UserDemotedProcessor", []string{"users.demote", "users.suspend"},
		func(_ context.Context, app core.App, ev events.Event) error {
			return q.EnqueueWith(app, cleanup.CleanupDemotedUserTask,
				cleanup.CleanupDemotedUserProps{UserID: ev.UserID}, jobs.Options{Key: ev.UserID})
		})
	q.Processor("UserSuspendedProcessor", []string{"users.suspend"},
		func(_ context.Context, app core.App, ev events.Event) error {
			_, err := records.SoftDelete(app, "oauth_authentications", dbx.HashExp{"userId": ev.UserID})
			return err
		})
	q.Processor("UserUpdatedProcessor", []string{"users.update"},
		func(_ context.Context, app core.App, ev events.Event) error {
			return sendEmailUpdatedEmail(app, cfg, ev)
		})
}

// sendWelcomeEmail is UserCreatedProcessor: a WelcomeEmail to a new user,
// or to an invited user once they accept the invite and sign in. An invited
// user got an InviteEmail when invited, so their users.create sends none.
func sendWelcomeEmail(app core.App, cfg auth.Config, ev events.Event) error {
	user, team, err := findUserAndTeam(app, ev.UserID, ev.TeamID)
	if user == nil || team == nil || err != nil {
		return err
	}
	if ev.Name == "users.create" && isInvited(user) {
		return nil
	}
	return mail.Schedule(app, &mail.WelcomeEmail{
		Recipient: recipient(user),
		Role:      user.GetString("role"),
		TeamURL:   auth.TeamURL(cfg, team),
	})
}

// sendEmailUpdatedEmail is UserUpdatedProcessor: it tells the previous
// address of a user whose email changed, so its owner can react to a change
// they did not expect.
func sendEmailUpdatedEmail(app core.App, cfg auth.Config, ev events.Event) error {
	if ev.Changes == nil {
		return nil
	}
	previous, _ := ev.Changes.Previous["email"].(string)
	email, _ := ev.Changes.Attributes["email"].(string)
	if previous == "" || email == "" || previous == email {
		return nil
	}

	// The user may have been deleted since, and the team keeps its name.
	user, err := records.FindByPk(app, collectionName, ev.UserID, true)
	if user == nil || err != nil {
		return err
	}
	team, err := app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		return err
	}
	return mail.Schedule(app, &mail.EmailUpdatedEmail{
		Recipient: mail.Recipient{To: previous, Language: user.GetString("language")},
		Email:     email,
		TeamName:  team.GetString("name"),
		TeamURL:   auth.TeamURL(cfg, team),
	})
}

// removeRelationships is UserDeletedProcessor: in one transaction it removes
// the deleted user's group memberships, sign-ins, document and collection
// memberships, subscriptions, API keys, OAuth grants and stars, takes them
// off owner lists, turns their personal collection into a private one that
// admins can recover, and disables the webhooks they created.
func removeRelationships(ctx context.Context, app core.App, userID, teamID string) error {
	byUser := dbx.HashExp{"userId": userID}
	return app.RunInTransaction(func(tx core.App) error {
		// Deleted one by one, so their groups are touched (individualHooks).
		var groupUsers []*core.Record
		if err := tx.RecordQuery("group_users").AndWhere(byUser).All(&groupUsers); err != nil {
			return err
		}
		for _, gu := range groupUsers {
			if err := tx.DeleteWithContext(ctx, gu); err != nil {
				return err
			}
		}

		// Bulk deletes, which run no hooks in Outline either.
		for _, table := range []string{"user_authentications", "user_permissions", "stars"} {
			if _, err := tx.NonconcurrentDB().Delete(table, byUser).Execute(); err != nil {
				return err
			}
		}
		for _, table := range []string{"subscriptions", "apiKeys", "oauth_authentications"} {
			if _, err := records.SoftDelete(tx, table, byUser); err != nil {
				return err
			}
		}

		now := types.NowDateTime().String()
		updates := []struct {
			table string
			set   dbx.Params
			where dbx.HashExp
		}{
			// The personal collection becomes an ordinary private collection.
			{"collections", dbx.Params{"ownerId": "", "updatedAt": now}, dbx.HashExp{"ownerId": userID, "deletedAt": ""}},
			{"webhook_subscriptions", dbx.Params{"enabled": false, "updatedAt": now}, dbx.HashExp{"createdById": userID, "enabled": true, "deletedAt": ""}},
		}
		for _, u := range updates {
			if _, err := tx.NonconcurrentDB().Update(u.table, u.set, u.where).Execute(); err != nil {
				return err
			}
		}

		// Owner lists of deleted records too, without touching updatedAt.
		for _, table := range []string{"documents", "collections"} {
			_, err := tx.NonconcurrentDB().NewQuery(`UPDATE {{` + table + `}} SET [[ownerIds]] = (
					SELECT json_group_array(value) FROM json_each([[ownerIds]]) WHERE value != {:user})
				WHERE [[teamId]] = {:team} AND EXISTS (SELECT 1 FROM json_each([[ownerIds]]) WHERE value = {:user})`).
				Bind(dbx.Params{"user": userID, "team": teamID}).Execute()
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// findUserAndTeam is User.findByPk and Team.findByPk: either is nil when it
// was deleted.
func findUserAndTeam(app core.App, userID, teamID string) (*core.Record, *core.Record, error) {
	user, err := findUser(app, userID)
	if user == nil || err != nil {
		return nil, nil, err
	}
	team, err := records.FindByPk(app, "teams", teamID, false)
	return user, team, err
}

// isInvited is User.isInvited: the user never signed in.
func isInvited(user *core.Record) bool { return user.GetDateTime("lastActiveAt").IsZero() }

// recipient addresses an email to user.
func recipient(user *core.Record) mail.Recipient {
	return mail.Recipient{To: user.GetString("email"), Language: user.GetString("language")}
}
