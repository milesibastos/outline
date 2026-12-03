package users

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// bindHooks binds the User model's hooks that are not tied to an endpoint:
// a jwtSecret for new users, the role change checks and effects, and the
// deletion of a replaced avatar that was the user's attachment.
func bindHooks(app core.App, deps service.Deps) {
	app.OnRecordCreate(collectionName).BindFunc(func(e *core.RecordEvent) error {
		// setRandomJwtSecret: email sign-in, email change and account
		// deletion codes are derived from it.
		if e.Record.GetString("jwtSecret") == "" {
			e.Record.Set("jwtSecret", security.RandomStringWithAlphabet(128, "0123456789abcdef"))
		}
		return e.Next()
	})
	app.OnRecordUpdate(collectionName).BindFunc(func(e *core.RecordEvent) error {
		orig := e.Record.Original()
		if err := checkRoleChange(e.App, e.Record, orig); err != nil {
			return err
		}
		if err := e.Next(); err != nil {
			return err
		}
		if err := updateMembershipPermissions(e.App, e.Record, orig); err != nil {
			return err
		}
		return files.DeleteReplacedAvatar(e.App, deps.Jobs, e.Record.GetString("teamId"), e.Record.Id,
			orig.GetString("avatarUrl"), e.Record.GetString("avatarUrl"))
	})
}

// checkRoleChange is User.checkRoleChange: an admin who is demoted or
// suspended must leave another active admin. Writes to users run in a
// transaction (events.Register), which SQLite serializes, so concurrent
// demotions cannot both count the other admin.
func checkRoleChange(app core.App, u, orig *core.Record) error {
	if orig.GetString("role") != policy.RoleAdmin {
		return nil
	}
	demoted := policy.IsRoleLower(u.GetString("role"), policy.RoleAdmin)
	suspended := orig.GetDateTime("suspendedAt").IsZero() && !u.GetDateTime("suspendedAt").IsZero()
	if !demoted && !suspended {
		return nil
	}
	n, err := otherAdmins(app, u)
	if err != nil {
		return err
	}
	if n == 0 {
		return api.ValidationError("At least one admin is required")
	}
	return nil
}

// otherAdmins counts the active admins of u's team other than u.
func otherAdmins(app core.App, u *core.Record) (int64, error) {
	return app.CountRecords(collectionName,
		dbx.HashExp{"teamId": u.GetString("teamId"), "role": policy.RoleAdmin, "suspendedAt": "", "deletedAt": ""},
		dbx.Not(dbx.HashExp{"id": u.Id}))
}

// updateMembershipPermissions is User.updateMembershipPermissions: a user
// demoted below member keeps read access only, on every membership.
func updateMembershipPermissions(app core.App, u, orig *core.Record) error {
	previous, role := orig.GetString("role"), u.GetString("role")
	if previous == "" || previous == role || !policy.IsRoleLower(role, policy.RoleMember) || policy.IsRoleLower(previous, policy.RoleViewer) {
		return nil
	}
	// A bulk update, as UserMembership.update, which also bumps updatedAt.
	_, err := app.DB().Update("user_permissions", dbx.Params{
		"permission": policy.PermissionRead,
		"updatedAt":  types.NowDateTime().String(),
	}, dbx.HashExp{"userId": u.Id}).Execute()
	return err
}
