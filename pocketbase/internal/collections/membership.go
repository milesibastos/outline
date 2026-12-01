package collections

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// membershipEvent is the event options of a membership change: it belongs
// to the collection ("collections.add_user"), as in UserMembership and
// GroupMembership.insertEvent.
func membershipEvent(ctx context.Context, name string, data map[string]any) context.Context {
	return reqctx.WithEvent(ctx, reqctx.EventOptions{Namespace: collectionsName, Name: name, Data: data})
}

// findMembership returns the membership of key (userId or groupId) on the
// collection, or nil.
func findMembership(app core.App, collection, collectionID, key, id string) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(collection).
		AndWhere(dbx.HashExp{"outlineCollectionId": collectionID, key: id}).
		Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// checkLastManager refuses to remove the last manage permission of a
// collection held by a user when no group holds one
// (UserMembership.validateLastAdminPermission).
func checkLastManager(app core.App, collectionID string) error {
	users, err := app.CountRecords(usersMembers, dbx.HashExp{"outlineCollectionId": collectionID, "permission": policy.PermissionAdmin})
	if err != nil {
		return err
	}
	groups, err := app.CountRecords(groupsMembers, dbx.HashExp{"outlineCollectionId": collectionID, "permission": policy.PermissionAdmin})
	if err != nil {
		return err
	}
	if users == 1 && groups == 0 {
		return api.ValidationError("At least one user or group must have manage permissions")
	}
	return nil
}

// saveUserMembership creates the user's membership on the collection with
// the permission, or changes the permission of an existing one, and records
// collections.add_user. An empty permission keeps an existing one and
// creates with fallback.
func saveUserMembership(ctx context.Context, app core.App, collectionID, userID, permission, fallback, actorID string) (*core.Record, error) {
	m, err := findMembership(app, usersMembers, collectionID, "userId", userID)
	if err != nil {
		return nil, err
	}
	if m != nil {
		if permission == "" || permission == m.GetString("permission") {
			return m, nil
		}
		if m.GetString("permission") == policy.PermissionAdmin {
			if err := checkLastManager(app, collectionID); err != nil {
				return nil, err
			}
		}
		m.Set("permission", permission)
		return m, app.SaveWithContext(membershipEvent(ctx, "add_user", map[string]any{"isNew": false}), m)
	}
	if permission == "" {
		permission = fallback
	}
	m, err = newRecord(app, usersMembers)
	if err != nil {
		return nil, err
	}
	m.Load(map[string]any{
		"outlineCollectionId": collectionID,
		"userId":              userID,
		"permission":          permission,
		"createdById":         actorID,
	})
	return m, app.SaveWithContext(membershipEvent(ctx, "add_user", map[string]any{"isNew": true}), m)
}

// grantOwnerAccess gives owners the manage permission (grantOwnerAccess).
func grantOwnerAccess(ctx context.Context, app core.App, collectionID string, userIDs []string, actorID string) error {
	for _, id := range userIDs {
		if _, err := saveUserMembership(ctx, app, collectionID, id, policy.PermissionAdmin, policy.PermissionAdmin, actorID); err != nil {
			return err
		}
	}
	return nil
}

// addCreatorMembership gives the creator of a new collection the manage
// permission, without an event (Collection.onAfterCreate).
func addCreatorMembership(ctx context.Context, app core.App, c *core.Record) error {
	existing, err := findMembership(app, usersMembers, c.Id, "userId", c.GetString("createdById"))
	if err != nil || existing != nil {
		return err
	}
	m, err := newRecord(app, usersMembers)
	if err != nil {
		return err
	}
	m.Load(map[string]any{
		"outlineCollectionId": c.Id,
		"userId":              c.GetString("createdById"),
		"permission":          policy.PermissionAdmin,
		"createdById":         c.GetString("createdById"),
	})
	return app.SaveWithContext(reqctx.WithoutEvent(ctx), m)
}

// userDefaultPermission is User.defaultCollectionPermission.
func userDefaultPermission(u *core.Record) string {
	if u.GetString("role") == policy.RoleViewer {
		return policy.PermissionRead
	}
	return policy.PermissionReadWrite
}
