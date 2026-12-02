package collections

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// memberKind is a kind of membership: a user's or a group's.
type memberKind struct {
	table string

	// key is the member's column and members its table.
	key, members string

	// added and removed name the events (collections.add_user).
	added, removed string

	// paranoid is set when deleted memberships are kept with a deletedAt,
	// like GroupMembership's ParanoidModel. They grant nothing.
	paranoid bool
}

var (
	userMember  = memberKind{table: usersMembers, key: "userId", members: "users", added: "add_user", removed: "remove_user"}
	groupMember = memberKind{table: groupsMembers, key: "groupId", members: "groups", added: "add_group", removed: "remove_group", paranoid: true}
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
	if m, err = records.NewIn(app, k.table); err != nil {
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
	m, err := records.NewIn(app, usersMembers)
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

// MembershipQuery is a collections.memberships or documents.memberships
// request (and their group_memberships): the model's id, the member name
// and permission filters, and the page.
type MembershipQuery struct {
	ID, Query, Permission string
	Page                  api.Pagination
}

// ReadMembershipQuery reads a memberships request body.
func ReadMembershipQuery(r *service.Request, b api.Body) (MembershipQuery, error) {
	var q MembershipQuery
	var err error
	if q.ID, err = b.ID("id"); err != nil {
		return q, err
	}
	if q.Query, err = b.String("query"); err != nil {
		return q, err
	}
	if q.Permission, _, err = b.OneOf("permission", policy.Permissions...); err != nil {
		return q, err
	}
	q.Page, err = api.Paginate(r.E, b)
	return q, err
}

// ListUserMemberships responds with a page of the user memberships in
// scope (an outlineCollectionId or documentId condition) and their users.
// clientPaging pages like paginateQuery, see api.PageQuery; otherwise the
// page is counted.
func ListUserMemberships(r *service.Request, q MembershipQuery, scope dbx.HashExp, clientPaging bool) error {
	pagination, ms, err := pageMemberships(r, q, userMember, scope, clientPaging)
	if err != nil {
		return err
	}
	userIDs := make([]string, len(ms))
	for i, m := range ms {
		userIDs[i] = m.GetString("userId")
	}
	users, err := present.ByID(r.E.App, "users", userIDs)
	if err != nil {
		return err
	}
	memberships := make([]any, len(ms))
	presentedUsers := make([]any, len(ms))
	for i, m := range ms {
		memberships[i] = present.Membership(m)
		presentedUsers[i] = present.User(users[m.GetString("userId")])
	}
	return api.OK(r.E, map[string]any{
		"pagination": pagination,
		"data":       map[string]any{"memberships": memberships, "users": presentedUsers},
	})
}

// ListGroupMemberships is ListUserMemberships for group memberships.
func ListGroupMemberships(r *service.Request, q MembershipQuery, scope dbx.HashExp, clientPaging bool) error {
	pagination, ms, err := pageMemberships(r, q, groupMember, scope, clientPaging)
	if err != nil {
		return err
	}
	groupIDs := make([]string, len(ms))
	for i, m := range ms {
		groupIDs[i] = m.GetString("groupId")
	}
	byID, err := present.ByID(r.E.App, "groups", groupIDs)
	if err != nil {
		return err
	}
	memberships := make([]any, len(ms))
	groupRecs := make([]*core.Record, len(ms))
	for i, m := range ms {
		memberships[i] = present.GroupMembership(m)
		groupRecs[i] = byID[m.GetString("groupId")]
	}
	groups, err := present.Groups(r.E.App, groupRecs)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": pagination,
		"data":       map[string]any{"groupMemberships": memberships, "groups": groups},
	})
}

// pageMemberships reads a page of memberships of a kind in scope, newest
// first, filtered by permission and by the member's name. Deleted members
// are left out.
func pageMemberships(r *service.Request, q MembershipQuery, k memberKind, scope dbx.HashExp, clientPaging bool) (map[string]any, []*core.Record, error) {
	app := r.E.App
	where := func(sq *dbx.SelectQuery) *dbx.SelectQuery {
		sq = sq.InnerJoin(k.members+" member", dbx.NewExp("member.id = [["+k.table+"."+k.key+"]] AND member.deletedAt = ''"))
		if live := k.live(); live != nil {
			sq = sq.AndWhere(live)
		}
		for col, v := range scope {
			sq = sq.AndWhere(dbx.HashExp{k.table + "." + col: v})
		}
		if q.Permission != "" {
			sq = sq.AndWhere(dbx.HashExp{k.table + ".permission": q.Permission})
		}

		// instr rather than LIKE: SQLite's LIKE has no escape character
		// unless one is declared, so a query with % or _ would not match.
		// lower() folds ASCII, as LIKE does.
		if q.Query != "" {
			sq = sq.AndWhere(dbx.NewExp("instr(lower([[member.name]]), lower({:query})) > 0", dbx.Params{"query": q.Query}))
		}
		return sq
	}
	find := func(offset, limit int) ([]*core.Record, error) {
		var ms []*core.Record
		err := where(app.RecordQuery(k.table)).OrderBy("[[" + k.table + ".createdAt]] DESC").
			Offset(int64(offset)).Limit(int64(limit)).All(&ms)
		return ms, err
	}
	count := func() (int, error) {
		var total int
		err := where(app.DB().Select("count(*)").From(k.table)).Row(&total)
		return total, err
	}
	if clientPaging {
		ms, pagination, err := api.PageQuery(r.E, q.Page, find, count)
		return pagination, ms, err
	}
	ms, err := find(q.Page.Offset, q.Page.Limit)
	if err != nil {
		return nil, nil, err
	}
	total, err := count()
	return q.Page.Page(total), ms, err
}
