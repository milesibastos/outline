package groups

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// --- groups.memberships ----------------------------------------------------

func (h *handlers) memberships(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	query, err := b.String("query")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", policy.GroupPermissions...)
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	if _, err := load(r, r.E.App, id, "read"); err != nil {
		return err
	}

	// Members whose user was deleted are left out, as the required include
	// of the paranoid User does.
	userJoin := "u.id = gu.userId AND u.deletedAt = ''"
	params := dbx.Params{}
	if query != "" {
		userJoin += ` AND u.name LIKE {:like} ESCAPE '\'`
		params["like"] = "%" + likeEscaper.Replace(query) + "%"
	}
	where := dbx.HashExp{"gu.groupId": id}
	if permission != "" {
		where["gu.permission"] = permission
	}
	var members []*core.Record
	err = r.E.App.RecordQuery(membersName).Select("gu.*").From(membersName+" gu").
		InnerJoin("users u", dbx.NewExp(userJoin, params)).Where(where).
		OrderBy("gu.createdAt DESC").Offset(int64(page.Offset)).Limit(int64(page.Limit)).
		All(&members)
	if err != nil {
		return err
	}
	var total int
	err = r.E.App.DB().Select("count(*)").From(membersName+" gu").
		InnerJoin("users u", dbx.NewExp(userJoin, params)).Where(where).Row(&total)
	if err != nil {
		return err
	}

	users, err := present.ByID(r.E.App, "users", append(fieldValues(members, "userId"), fieldValues(members, "createdById")...))
	if err != nil {
		return err
	}
	groupMemberships := make([]any, len(members))
	presentedUsers := make([]any, len(members))
	for i, m := range members {
		user := users[m.GetString("userId")]
		groupMemberships[i] = present.GroupUser(m, user, notDeleted(users[m.GetString("createdById")]))
		presentedUsers[i] = present.User(user)
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(total),
		"data":       map[string]any{"groupMemberships": groupMemberships, "users": presentedUsers},
	})
}

// notDeleted returns the user unless it is deleted, as a paranoid include.
func notDeleted(u *core.Record) *core.Record {
	if u == nil || !u.GetDateTime("deletedAt").IsZero() {
		return nil
	}
	return u
}

// --- groups.add_user, remove_user and update_user --------------------------

// loadForMembers authorizes changing the members of a group: "update", and
// the group must not be synced from a provider.
func loadForMembers(r *service.Request, tx core.App, id string) (*policy.Group, error) {
	g, err := load(r, tx, id, "update")
	if err != nil {
		return nil, err
	}
	if g.Synced {
		return nil, errSynced
	}
	return g, nil
}

// findMember returns the user's membership of the group, or nil.
func findMember(app core.App, groupID, userID string) (*core.Record, error) {
	ms, err := app.FindAllRecords(membersName, dbx.HashExp{"groupId": groupID, "userId": userID})
	if err != nil || len(ms) == 0 {
		return nil, err
	}
	return ms[0], nil
}

// respondMember answers add_user and update_user: the user, their
// membership and the group.
func respondMember(r *service.Request, user, member *core.Record) error {
	group, err := r.E.App.FindRecordById(groupsName, member.GetString("groupId"))
	if err != nil {
		return err
	}
	g, err := presentOne(r.E.App, group)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": map[string]any{
		"users":            []any{present.User(user)},
		"groupMemberships": []any{present.GroupUser(member, user, nil)},
		"groups":           []any{g},
	}})
}

func (h *handlers) addUser(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	userID, err := b.UUID("userId")
	if err != nil {
		return err
	}
	permission, permissionSet, err := b.OneOf("permission", policy.GroupPermissions...)
	if err != nil {
		return err
	}

	var user, member *core.Record
	var created bool
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		var err error
		if user, err = collections.FindTeamUser(tx, r.Actor, userID); err != nil {
			return err
		}
		if user.GetString("role") == policy.RoleGuest {
			return api.ValidationError("Guests cannot be added to groups")
		}
		g, err := loadForMembers(r, tx, id)
		if err != nil {
			return err
		}
		if member, err = findMember(tx, g.Id, user.Id); err != nil {
			return err
		}
		if member == nil {
			created = true
			if member, err = records.NewIn(tx, membersName); err != nil {
				return err
			}
			if !permissionSet {
				permission = policy.GroupPermissionMember
			}
			member.Load(map[string]any{
				"groupId": g.Id, "userId": user.Id, "createdById": r.Actor.ID(), "permission": permission,
			})
			return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "add_user"}), member)
		}
		// An existing member keeps their permission unless one is given.
		if permissionSet && member.GetString("permission") != permission {
			member.Set("permission", permission)
			return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), member)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if created {
		h.deps.Disconnect(r, []string{user.Id})
	}
	return respondMember(r, user, member)
}

func (h *handlers) removeUser(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	userID, err := b.UUID("userId")
	if err != nil {
		return err
	}
	var removed bool
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		g, err := loadForMembers(r, tx, id)
		if err != nil {
			return err
		}
		user, err := collections.FindTeamUser(tx, r.Actor, userID)
		if err != nil {
			return err
		}
		member, err := findMember(tx, g.Id, user.Id)
		if err != nil || member == nil {
			return err
		}
		removed = true
		return tx.DeleteWithContext(r.Audited(reqctx.EventOptions{Name: "remove_user"}), member)
	})
	if err != nil {
		return err
	}
	if removed {
		h.deps.Disconnect(r, []string{userID})
	}
	group, err := r.E.App.FindRecordById(groupsName, id)
	if err != nil {
		return err
	}
	g, err := presentOne(r.E.App, group)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": map[string]any{"groups": []any{g}}})
}

func (h *handlers) updateUser(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	userID, err := b.UUID("userId")
	if err != nil {
		return err
	}
	permission, ok, err := b.OneOf("permission", policy.GroupPermissions...)
	if err != nil {
		return err
	}
	if !ok {
		return api.ValidationError("permission: Required")
	}

	var user, member *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		g, err := loadForMembers(r, tx, id)
		if err != nil {
			return err
		}
		if user, err = collections.FindTeamUser(tx, r.Actor, userID); err != nil {
			return err
		}
		if member, err = findMember(tx, g.Id, user.Id); err != nil {
			return err
		}
		if member == nil {
			return api.NotFoundError()
		}
		if member.GetString("permission") == permission {
			return nil
		}
		member.Set("permission", permission)
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), member)
	})
	if err != nil {
		return err
	}
	return respondMember(r, user, member)
}
