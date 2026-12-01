package documents

import (
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// --- documents.add_user and remove_user ------------------------------------

func (h *handlers) addUser(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	userID, err := b.UUID("userId")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", policy.Permissions...)
	if err != nil {
		return err
	}
	owner, ownerSet, err := api.Get[bool](b, "owner")
	if err != nil {
		return err
	}
	if owner && permission != "" && permission != policy.PermissionAdmin {
		return api.ValidationError("Owners must have the manage permission")
	}
	// Users can only change their own ownership, not their own access.
	isSelf := userID == r.Actor.ID()
	if isSelf && !ownerSet {
		return api.ValidationError("You cannot invite yourself")
	}

	var (
		docID   string
		user, m *core.Record
		changed bool
	)
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := load(r, tx, id, "manageUsers", false)
		if err != nil {
			return err
		}
		docID = d.Id
		if user, err = collections.FindTeamUser(tx, r.Actor, userID); err != nil {
			return err
		}
		scope := collections.DocumentScope(d.Id)
		switch {
		case isSelf && !owner:
			changed = true
			if err := removeOwner(r, tx, d.Record, userID); err != nil {
				return err
			}
		case owner:
			if !policy.CanDocument(r.Actor, "manageOwners", d) {
				return api.AuthorizationError()
			}
			changed = true
			if err := addOwner(r, tx, d.Record, userID); err != nil {
				return err
			}
		default:
			// New memberships go first in the user's "Shared with me".
			first, err := repo.EdgeIndex(tx, "user_permissions", dbx.HashExp{"userId": userID}, "[[index]] ASC", "[[updatedAt]] DESC")
			if err != nil {
				return err
			}
			index, err := fractional.Between("", first)
			if err != nil {
				return err
			}
			m, err = collections.SaveMembership(r.Ctx, tx, collections.UserMember, scope, userID, permission,
				collections.UserDefaultPermission(user), r.Actor.ID(), map[string]any{"index": index})
			if err != nil {
				return err
			}
			// Owners must be able to manage the document, so other access
			// removes the ownership.
			if ownerSet || m.GetString("permission") != policy.PermissionAdmin {
				before := d.GetStringSlice("ownerIds")
				if err := removeOwner(r, tx, d.Record, userID); err != nil {
					return err
				}
				changed = !collections.SameSet(before, d.GetStringSlice("ownerIds"))
			}
			return nil
		}
		m, err = collections.FindMembership(tx, collections.UserMember, scope, userID)
		return err
	})
	if err != nil {
		return err
	}
	memberships, documents := []any{}, []any{}
	if m != nil {
		memberships = append(memberships, present.Membership(m))
	}
	if changed {
		d, err := load(r, r.E.App, docID, "read", false)
		if err != nil {
			return err
		}
		presented, err := r.Present.Document(r.Ctx, d, present.DocumentOptions{})
		if err != nil {
			return err
		}
		documents = append(documents, presented)
	}
	return api.OK(r.E, map[string]any{"data": map[string]any{
		"users":       []any{present.User(user)},
		"memberships": memberships,
		"documents":   documents,
	}})
}

// addOwner is Document.addOwner: the user becomes an owner and gets the
// manage permission.
func addOwner(r *service.Request, tx core.App, d *core.Record, userID string) error {
	before := d.GetStringSlice("ownerIds")
	if !slices.Contains(before, userID) {
		ids, err := collections.ValidateOwners(tx, r.Actor, append(slices.Clone(before), userID), before)
		if err != nil {
			return err
		}
		d.Set("ownerIds", ids)
		if err := tx.SaveWithContext(r.Ctx, d); err != nil {
			return err
		}
	}
	return collections.GrantOwnerAccess(r.Ctx, tx, collections.DocumentScope(d.Id), []string{userID}, r.Actor.ID())
}

// removeOwner is Document.removeOwner: the user stops being an owner,
// keeping their access.
func removeOwner(r *service.Request, tx core.App, d *core.Record, userID string) error {
	before := d.GetStringSlice("ownerIds")
	if !slices.Contains(before, userID) {
		return nil
	}
	d.Set("ownerIds", slices.DeleteFunc(slices.Clone(before), func(id string) bool { return id == userID }))
	return tx.SaveWithContext(r.Ctx, d)
}

func (h *handlers) removeUser(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	userID, err := b.UUID("userId")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		// Users can leave a document they can read.
		action := "manageUsers"
		if userID == r.Actor.ID() {
			action = "read"
		}
		d, err := load(r, tx, id, action, false)
		if err != nil {
			return err
		}
		if _, err := collections.FindTeamUser(tx, r.Actor, userID); err != nil {
			return err
		}
		if err := removeMembership(r, tx, collections.UserMember, d.Id, userID); err != nil {
			return err
		}
		return removeOwner(r, tx, d.Record, userID)
	})
	if err != nil {
		return err
	}
	h.deps.Disconnect(r, []string{userID})
	return api.OK(r.E, map[string]any{"success": true})
}

// removeMembership deletes a membership of the document that is not
// inherited from a parent.
func removeMembership(r *service.Request, tx core.App, k collections.MemberKind, documentID, memberID string) error {
	scope := collections.DocumentScope(documentID)
	m, err := collections.FindMembership(tx, k, scope, memberID)
	if err != nil {
		return err
	}
	if m == nil {
		return api.NotFoundError()
	}
	if m.GetString("sourceId") != "" {
		return api.ValidationError("Cannot remove access that is inherited from a parent document")
	}
	return tx.DeleteWithContext(collections.MembershipEvent(r.Ctx, k, scope, k.Removed(), m, nil), m)
}

// --- documents.add_group and remove_group ----------------------------------

func (h *handlers) addGroup(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	groupID, err := b.UUID("groupId")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", policy.Permissions...)
	if err != nil {
		return err
	}
	var m *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := load(r, tx, id, "manageUsers", false)
		if err != nil {
			return err
		}
		if _, err := collections.FindTeamGroup(tx, r.Actor, groupID); err != nil {
			return err
		}
		m, err = collections.SaveMembership(r.Ctx, tx, collections.GroupMember, collections.DocumentScope(d.Id), groupID,
			permission, policy.PermissionReadWrite, r.Actor.ID(), nil)
		return err
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": map[string]any{
		"groupMemberships": []any{present.GroupMembership(m)},
	}})
}

func (h *handlers) removeGroup(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	groupID, err := b.UUID("groupId")
	if err != nil {
		return err
	}
	var members []string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := load(r, tx, id, "manageUsers", false)
		if err != nil {
			return err
		}
		if _, err := collections.FindTeamGroup(tx, r.Actor, groupID); err != nil {
			return err
		}
		if err := removeMembership(r, tx, collections.GroupMember, d.Id, groupID); err != nil {
			return err
		}
		return tx.DB().Select("userId").From("group_users").Where(dbx.HashExp{"groupId": groupID}).Column(&members)
	})
	if err != nil {
		return err
	}
	h.deps.Disconnect(r, members)
	return api.OK(r.E, map[string]any{"success": true})
}
