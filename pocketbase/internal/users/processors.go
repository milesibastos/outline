package users

import (
	"context"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports the event processors of users in
// server/queues/processors: UserCreatedProcessor, UserDeletedProcessor,
// UserDemotedProcessor, UserSuspendedProcessor and UserUpdatedProcessor.

// RegisterTasks registers the user event processors on q. cfg builds
// the workspace URLs in their emails.
func RegisterTasks(q *jobs.Queue, cfg auth.Config) {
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
			_, err := records.SoftDelete(app, oauth.AuthenticationsCollection, dbx.HashExp{"userId": ev.UserID})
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
	// The user or team may have been deleted since.
	user, err := findUser(app, ev.UserID)
	if user == nil || err != nil {
		return err
	}
	team, err := records.FindByPk(app, "teams", ev.TeamID, false)
	if team == nil || err != nil {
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

	// The user may have been deleted since. Like the withTeam scope's
	// required include, a deleted or missing team sends nothing.
	user, err := records.FindByPk(app, collectionName, ev.UserID, true)
	if user == nil || err != nil {
		return err
	}
	team, err := records.FindByPk(app, "teams", user.GetString("teamId"), false)
	if team == nil || err != nil {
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
//
// The conditions name the team, and match the partial indexes, so no
// statement scans a whole table while it holds the write lock.
func removeRelationships(ctx context.Context, app core.App, userID, teamID string) error {
	byUser := dbx.HashExp{"userId": userID}
	return app.RunInTransaction(func(tx core.App) error {
		// Deleted one by one, so their groups are touched (individualHooks).
		var groupUsers []*core.Record
		if err := tx.RecordQuery("group_users").AndWhere(byUser).All(&groupUsers); err != nil {
			return err
		}
		for _, gu := range groupUsers {
			if err := tx.WithContext(ctx).Delete(gu); err != nil {
				return err
			}
		}

		// Bulk deletes, which run no hooks in Outline either.
		db := tx.NonconcurrentDB()
		for _, table := range []string{"user_authentications", "user_permissions", "stars"} {
			if _, err := db.Delete(table, byUser).Execute(); err != nil {
				return err
			}
		}
		for _, d := range []struct {
			table string
			where dbx.Expression
		}{
			// A subscription is to a document or to a collection.
			{"subscriptions", dbx.And(byUser, dbx.NewExp("[[documentId]] != ''"))},
			{"subscriptions", dbx.And(byUser, dbx.NewExp("[[outlineCollectionId]] != ''"))},
			{"apiKeys", byUser},
			{oauth.AuthenticationsCollection, byUser},
		} {
			if _, err := records.SoftDelete(tx, d.table, d.where); err != nil {
				return err
			}
		}

		// The personal collection becomes an ordinary private collection.
		now := types.NowDateTime().String()
		_, err := db.Update("collections", dbx.Params{"ownerId": "", "updatedAt": now}, dbx.And(
			dbx.HashExp{"ownerId": userID, "teamId": teamID, "deletedAt": ""}, dbx.NewExp("[[ownerId]] != ''"))).Execute()
		if err != nil {
			return err
		}
		_, err = db.Update("webhook_subscriptions", dbx.Params{"enabled": false, "updatedAt": now},
			dbx.HashExp{"teamId": teamID, "createdById": userID, "enabled": true, "deletedAt": ""}).Execute()
		if err != nil {
			return err
		}

		// Owner lists of deleted records too, without touching updatedAt.
		// instr skips parsing the JSON of rows that cannot name the user.
		for _, table := range []string{"documents", "collections"} {
			_, err := db.NewQuery(`UPDATE {{` + table + `}} SET [[ownerIds]] = (
					SELECT json_group_array(value) FROM json_each([[ownerIds]]) WHERE value != {:user})
				WHERE [[teamId]] = {:team} AND instr([[ownerIds]], {:user}) > 0
					AND EXISTS (SELECT 1 FROM json_each([[ownerIds]]) WHERE value = {:user})`).
				Bind(dbx.Params{"user": userID, "team": teamID}).Execute()
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// isInvited is User.isInvited: the user never signed in.
func isInvited(user *core.Record) bool { return user.GetDateTime("lastActiveAt").IsZero() }

// recipient addresses an email to user.
func recipient(user *core.Record) mail.Recipient {
	return mail.Recipient{To: user.GetString("email"), Language: user.GetString("language")}
}
