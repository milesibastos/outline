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

// memberKind is a kind of collection membership: a user's or a group's.
type memberKind struct {
	table string

	// key is the member's column.
	key string

	// added and removed name the events (collections.add_user).
	added, removed string

	// paranoid is set when deleted memberships are kept with a deletedAt,
	// like GroupMembership's ParanoidModel. They grant nothing.
	paranoid bool
}

var (
	userMember  = memberKind{table: usersMembers, key: "userId", added: "add_user", removed: "remove_user"}
	groupMember = memberKind{table: groupsMembers, key: "groupId", added: "add_group", removed: "remove_group", paranoid: true}
)

// live returns the condition that leaves out deleted memberships of the
// kind, or nil when it keeps none.
func (k memberKind) live() dbx.Expression {
	if !k.paranoid {
		return nil
	}
	return dbx.HashExp{k.table + ".deletedAt": ""}
}

// membershipEvent is the event options of a membership change: it belongs
// to the collection ("collections.add_user"), as in UserMembership and
// GroupMembership.insertEvent. Group events carry the membership's id.
func membershipEvent(ctx context.Context, k memberKind, name string, m *core.Record, data map[string]any) context.Context {
	if k == groupMember {
		if data == nil {
			data = map[string]any{}
		}
		data["membershipId"] = m.Id
	}
	return reqctx.WithEvent(ctx, reqctx.EventOptions{Namespace: collectionsName, Name: name, Data: data})
}

// findMembership returns the membership of a user or group on the
// collection, or nil.
func findMembership(app core.App, k memberKind, collectionID, id string) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(k.table).
		AndWhere(dbx.HashExp{"outlineCollectionId": collectionID, k.key: id}).
		AndWhere(k.live()).
		Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// checkLastManager refuses to remove the manage permission of a
// membership of kind k when it is the collection's last one: the last user
// manager while no group manages it, or the last group manager while no
// user does (UserMembership and GroupMembership.validateLastAdminPermission).
func checkLastManager(app core.App, k memberKind, collectionID string) error {
	var counts struct {
		Users  int `db:"users"`
		Groups int `db:"groups"`
	}
	err := app.DB().NewQuery(`SELECT
		(SELECT count(*) FROM user_permissions WHERE outlineCollectionId = {:c} AND permission = {:p}) AS users,
		(SELECT count(*) FROM group_permissions WHERE outlineCollectionId = {:c} AND permission = {:p} AND deletedAt = '') AS groups`).
		Bind(dbx.Params{"c": collectionID, "p": policy.PermissionAdmin}).One(&counts)
	if err != nil {
		return err
	}
	last := counts.Users == 1 && counts.Groups == 0
	if k == groupMember {
		last = counts.Users == 0 && counts.Groups == 1
	}
	if last {
		return api.ValidationError("At least one user or group must have manage permissions")
	}
	return nil
}

// saveMembership creates the membership of a user or group on the
// collection with the permission, or changes the permission of an existing
// one, and records collections.add_user or add_group. An empty permission
// keeps an existing one and creates with fallback.
func saveMembership(ctx context.Context, app core.App, k memberKind, collectionID, id, permission, fallback, actorID string) (*core.Record, error) {
	m, err := findMembership(app, k, collectionID, id)
	if err != nil {
		return nil, err
	}
	if m != nil {
		if permission == "" || permission == m.GetString("permission") {
			return m, nil
		}
		if m.GetString("permission") == policy.PermissionAdmin {
			if err := checkLastManager(app, k, collectionID); err != nil {
				return nil, err
			}
		}
		m.Set("permission", permission)
		return m, app.SaveWithContext(membershipEvent(ctx, k, k.added, m, map[string]any{"isNew": false}), m)
	}
	if permission == "" {
		permission = fallback
	}
	if m, err = newRecord(app, k.table); err != nil {
		return nil, err
	}
	m.Load(map[string]any{
		"outlineCollectionId": collectionID,
		k.key:                 id,
		"permission":          permission,
		"createdById":         actorID,
	})
	return m, app.SaveWithContext(membershipEvent(ctx, k, k.added, m, map[string]any{"isNew": true}), m)
}

// grantOwnerAccess gives owners the manage permission (grantOwnerAccess).
func grantOwnerAccess(ctx context.Context, app core.App, collectionID string, userIDs []string, actorID string) error {
	for _, id := range userIDs {
		if _, err := saveMembership(ctx, app, userMember, collectionID, id, policy.PermissionAdmin, policy.PermissionAdmin, actorID); err != nil {
			return err
		}
	}
	return nil
}

// ensureManager gives a user the manage permission when they have no
// membership, without an event: the creator of a collection
// (Collection.onAfterCreate), or the user who makes it private.
func ensureManager(ctx context.Context, app core.App, collectionID, userID string) error {
	existing, err := findMembership(app, userMember, collectionID, userID)
	if err != nil || existing != nil {
		return err
	}
	m, err := newRecord(app, usersMembers)
	if err != nil {
		return err
	}
	m.Load(map[string]any{
		"outlineCollectionId": collectionID,
		"userId":              userID,
		"permission":          policy.PermissionAdmin,
		"createdById":         userID,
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
