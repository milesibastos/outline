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

// MemberKind is a kind of membership: a user's or a group's.
type MemberKind struct {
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
	// UserMember is a user's membership (UserMembership).
	UserMember = MemberKind{table: usersMembers, key: "userId", members: "users", added: "add_user", removed: "remove_user"}

	// GroupMember is a group's membership (GroupMembership).
	GroupMember = MemberKind{table: groupsMembers, key: "groupId", members: "groups", added: "add_group", removed: "remove_group", paranoid: true}
)

// Scope is the collection or document a membership grants access to.
type Scope struct {
	// Column is the membership column that points at it, and Namespace
	// the namespace of the membership events (collections.add_user).
	Column, Namespace, ID string
}

// CollectionScope is the scope of the memberships of a collection.
func CollectionScope(id string) Scope { return Scope{"outlineCollectionId", collectionsName, id} }

// DocumentScope is the scope of the memberships of a document.
func DocumentScope(id string) Scope { return Scope{"documentId", documentsName, id} }

// live returns the condition that leaves out deleted memberships of the
// kind, or nil when it keeps none.
func (k MemberKind) live() dbx.Expression {
	if !k.paranoid {
		return nil
	}
	return dbx.HashExp{k.table + ".deletedAt": ""}
}

// membershipEvent is the event options of a membership change: it belongs
// to the collection or document ("collections.add_user"), as in
// UserMembership and GroupMembership.insertEvent. Group events carry the
// membership's id.
func membershipEvent(ctx context.Context, k MemberKind, s Scope, name string, m *core.Record, data map[string]any) context.Context {
	if k == GroupMember {
		if data == nil {
			data = map[string]any{}
		}
		data["membershipId"] = m.Id
	}
	return reqctx.WithEvent(ctx, reqctx.EventOptions{Namespace: s.Namespace, Name: name, Data: data})
}

// FindMembership returns the membership of a user or group on the
// collection or document, or nil.
func FindMembership(app core.App, k MemberKind, s Scope, id string) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(k.table).
		AndWhere(dbx.HashExp{s.Column: s.ID, k.key: id}).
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
func checkLastManager(app core.App, k MemberKind, collectionID string) error {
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
	if k == GroupMember {
		last = counts.Users == 0 && counts.Groups == 1
	}
	if last {
		return api.ValidationError("At least one user or group must have manage permissions")
	}
	return nil
}

// SaveMembership creates the membership of a user or group with the
// permission, or gives an existing one the permission and detaches it from
// its source, and records add_user or add_group. An empty permission keeps
// an existing one and creates with fallback. onCreate, when set, gives more
// fields of a new membership.
func SaveMembership(ctx context.Context, app core.App, k MemberKind, s Scope, id, permission, fallback, actorID string, onCreate func() (map[string]any, error)) (*core.Record, error) {
	m, err := FindMembership(app, k, s, id)
	if err != nil {
		return nil, err
	}
	if m != nil {
		if permission == "" || (permission == m.GetString("permission") && m.GetString("sourceId") == "") {
			return m, nil
		}
		if s.Namespace == collectionsName && m.GetString("permission") == policy.PermissionAdmin {
			if err := checkLastManager(app, k, s.ID); err != nil {
				return nil, err
			}
		}
		m.Set("permission", permission)
		m.Set("sourceId", "")
		return m, app.SaveWithContext(membershipEvent(ctx, k, s, k.added, m, map[string]any{"isNew": false}), m)
	}
	if permission == "" {
		permission = fallback
	}
	if m, err = records.NewIn(app, k.table); err != nil {
		return nil, err
	}
	if onCreate != nil {
		fields, err := onCreate()
		if err != nil {
			return nil, err
		}
		m.Load(fields)
	}
	m.Load(map[string]any{
		s.Column:      s.ID,
		k.key:         id,
		"permission":  permission,
		"createdById": actorID,
	})
	return m, app.SaveWithContext(membershipEvent(ctx, k, s, k.added, m, map[string]any{"isNew": true}), m)
}

// DeleteMembership deletes a membership and records remove_user or
// remove_group.
func DeleteMembership(ctx context.Context, app core.App, k MemberKind, s Scope, m *core.Record) error {
	return app.DeleteWithContext(membershipEvent(ctx, k, s, k.removed, m, nil), m)
}

// GroupUserIDs returns the ids of the group's members.
func GroupUserIDs(app core.App, groupID string) ([]string, error) {
	var ids []string
	err := app.DB().Select("userId").From("group_users").Where(dbx.HashExp{"groupId": groupID}).Column(&ids)
	return ids, err
}

// GrantOwnerAccess gives owners the manage permission (grantOwnerAccess).
func GrantOwnerAccess(ctx context.Context, app core.App, s Scope, userIDs []string, actorID string) error {
	for _, id := range userIDs {
		if _, err := SaveMembership(ctx, app, UserMember, s, id, policy.PermissionAdmin, policy.PermissionAdmin, actorID, nil); err != nil {
			return err
		}
	}
	return nil
}

// EnsureManager gives a user the manage permission when they have no
// membership, without an event: the creator of a collection
// (Collection.onAfterCreate), or the user who makes it private.
func EnsureManager(ctx context.Context, app core.App, collectionID, userID string) error {
	existing, err := FindMembership(app, UserMember, CollectionScope(collectionID), userID)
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

// UserDefaultPermission is User.defaultCollectionPermission and
// defaultDocumentPermission.
func UserDefaultPermission(u *core.Record) string {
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
	if q.Permission, _, err = b.Enum("permission", false, policy.Permissions...); err != nil {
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
	pagination, ms, err := pageMemberships(r, q, UserMember, scope, clientPaging)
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
	pagination, ms, err := pageMemberships(r, q, GroupMember, scope, clientPaging)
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
func pageMemberships(r *service.Request, q MembershipQuery, k MemberKind, scope dbx.HashExp, clientPaging bool) (map[string]any, []*core.Record, error) {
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
