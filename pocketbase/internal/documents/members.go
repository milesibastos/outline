package documents

import (
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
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
		d       *policy.Document
		user, m *core.Record
		changed bool
	)
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		var err error
		if d, err = Load(r, tx, id, "manageUsers", false); err != nil {
			return err
		}
		if user, err = collections.FindTeamUser(tx, r.Actor, userID); err != nil {
			return err
		}
		scope := collections.DocumentScope(d.Id)
		switch {
		case isSelf && !owner:
			changed = true
			if _, err := removeOwner(r, tx, d.Record, userID); err != nil {
				return err
			}
			m, err = collections.FindMembership(tx, collections.UserMember, scope, userID)
			return err
		case owner:
			if !policy.CanDocument(r.Actor, "manageOwners", d) {
				return api.AuthorizationError()
			}
			changed = true
			ids := d.GetStringSlice("ownerIds")
			if !slices.Contains(ids, userID) {
				if _, err := setOwners(r, tx, d.Record, append(slices.Clone(ids), userID)); err != nil {
					return err
				}
			}
			m, err = collections.SaveMembership(r.Ctx, tx, collections.UserMember, scope, userID,
				policy.PermissionAdmin, policy.PermissionAdmin, r.Actor.ID(), nil)
			return err
		}

		// New memberships go first in the user's "Shared with me".
		firstInSharedWithMe := func() (map[string]any, error) {
			first, err := repo.EdgeIndex(tx, "user_permissions", dbx.HashExp{"userId": userID}, "[[index]] ASC", "[[updatedAt]] DESC")
			if err != nil {
				return nil, err
			}
			index, err := fractional.Between("", first)
			return map[string]any{"index": index}, err
		}
		m, err = collections.SaveMembership(r.Ctx, tx, collections.UserMember, scope, userID, permission,
			collections.UserDefaultPermission(user), r.Actor.ID(), firstInSharedWithMe)
		if err != nil {
			return err
		}

		// Owners must be able to manage the document, so other access
		// removes the ownership.
		if ownerSet || m.GetString("permission") != policy.PermissionAdmin {
			changed, err = removeOwner(r, tx, d.Record, userID)
		}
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

// setOwners is Document.setOwnerIds and its save: the document gets the
// validated owners, and the new ones the manage permission. It reports
// whether the owners changed.
//
// Like Document.addOwner and removeOwner, the save records
// documents.update and is silent: updatedAt keeps its value. PocketBase's
// autodate field has no such switch, so the value is written back.
func setOwners(r *service.Request, tx core.App, d *core.Record, ownerIDs []string) (bool, error) {
	before := d.GetStringSlice("ownerIds")
	ids, err := collections.ValidateOwners(tx, r.Actor, ownerIDs, before)
	if err != nil || collections.SameSet(before, ids) {
		return false, err
	}
	d.Set("ownerIds", ids)
	updatedAt := d.GetDateTime("updatedAt")
	if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), d); err != nil {
		return false, err
	}
	if _, err := tx.DB().Update(documentsName, dbx.Params{"updatedAt": updatedAt.String()}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
		return false, err
	}
	d.SetRaw("updatedAt", updatedAt)
	return true, grantOwnerAccess(r, tx, d, list.SubtractSlice(ids, before))
}

// removeOwner is Document.removeOwner: the user stops being an owner,
// keeping their access.
func removeOwner(r *service.Request, tx core.App, d *core.Record, userID string) (bool, error) {
	ids := d.GetStringSlice("ownerIds")
	return setOwners(r, tx, d, slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == userID }))
}

// grantOwnerAccess is Document.grantOwnerAccess: owners get the manage
// permission on the document.
func grantOwnerAccess(r *service.Request, tx core.App, d *core.Record, userIDs []string) error {
	return collections.GrantOwnerAccess(r.Ctx, tx, collections.DocumentScope(d.Id), userIDs, r.Actor.ID())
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
		d, err := Load(r, tx, id, action, false)
		if err != nil {
			return err
		}
		if _, err := collections.FindTeamUser(tx, r.Actor, userID); err != nil {
			return err
		}
		if err := removeMembership(r, tx, collections.UserMember, d.Id, userID); err != nil {
			return err
		}
		_, err = removeOwner(r, tx, d.Record, userID)
		return err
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
	return collections.DeleteMembership(r.Ctx, tx, k, scope, m)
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
		d, err := Load(r, tx, id, "manageUsers", false)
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
		d, err := Load(r, tx, id, "manageUsers", false)
		if err != nil {
			return err
		}
		if _, err := collections.FindTeamGroup(tx, r.Actor, groupID); err != nil {
			return err
		}
		if err := removeMembership(r, tx, collections.GroupMember, d.Id, groupID); err != nil {
			return err
		}
		members, err = collections.GroupUserIDs(tx, groupID)
		return err
	})
	if err != nil {
		return err
	}
	h.deps.Disconnect(r, members)
	return api.OK(r.E, map[string]any{"success": true})
}
