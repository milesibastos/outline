package policy

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
)

// This file ports server/policies/group.ts.

// Group permissions (GroupPermission): what a member may do with the group
// itself, not the access the group grants.
const (
	GroupPermissionAdmin  = "admin"
	GroupPermissionMember = "member"
)

// GroupPermissions are the values of group_users.permission.
var GroupPermissions = []string{GroupPermissionAdmin, GroupPermissionMember}

// GroupActions are the abilities on a group, in the order Outline registers
// them.
var GroupActions = []string{"read", "update", "delete"}

// Group is a group with what its policy reads, as Outline loads it with
// groupUsers for the actor and externalGroups.
type Group struct {
	*core.Record

	// Admin reports whether the actor is an admin of the group.
	Admin bool

	// Synced reports whether the group is synced from an authentication
	// provider (it has external groups).
	Synced bool
}

// CanCreateGroup is "createGroup" on the actor's team.
func CanCreateGroup(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() }

// CanListGroups is "listGroups" on the actor's team.
func CanListGroups(a *Actor) bool { return a.isTeam(a.Team) && !a.IsGuest() }

// CanGroup reports whether the actor may take the action on g. A nil group
// allows nothing, as authorize does with a missing model.
func CanGroup(a *Actor, action string, g *Group) bool {
	if g == nil || !a.inTeam(g.Record) {
		return false
	}
	switch action {
	case "read":
		return !a.IsGuest()
	case "update":
		// isGroupAdmin: an admin of the group, or of the workspace.
		return g.Admin || a.IsAdmin()
	case "delete":
		return a.IsAdmin() && !g.Synced
	}
	return false
}

// GroupPolicies serializes the actor's abilities on each group.
func GroupPolicies(a *Actor, gs []*Group) []Policy {
	out := make([]Policy, len(gs))
	for i, g := range gs {
		abilities := make(map[string]Ability, len(GroupActions))
		for _, action := range GroupActions {
			abilities[action] = CanGroup(a, action, g)
		}
		out[i] = Policy{ID: g.Id, Abilities: abilities}
	}
	return out
}

// LoadGroup loads one group's policy data; a nil record gives a nil group.
func LoadGroup(app core.App, actor *Actor, rec *core.Record) (*Group, error) {
	if rec == nil {
		return nil, nil
	}
	gs, err := LoadGroups(app, actor, []*core.Record{rec})
	if err != nil {
		return nil, err
	}
	return gs[0], nil
}

// LoadGroups reads, in two queries, which of the groups the actor
// administers and which are synced from an authentication provider.
func LoadGroups(app core.App, actor *Actor, recs []*core.Record) ([]*Group, error) {
	out := make([]*Group, len(recs))
	if len(recs) == 0 {
		return out, nil
	}
	ids := make([]string, len(recs))
	for i, r := range recs {
		ids[i] = r.Id
	}
	in := dbx.In("groupId", list.ToInterfaceSlice(ids)...)
	var admin, synced []string
	err := app.DB().Select("groupId").From("group_users").
		Where(dbx.HashExp{"userId": actor.ID(), "permission": GroupPermissionAdmin}).AndWhere(in).
		Column(&admin)
	if err != nil {
		return nil, err
	}
	err = app.DB().Select("groupId").Distinct(true).From("external_groups").Where(in).Column(&synced)
	if err != nil {
		return nil, err
	}
	for i, r := range recs {
		out[i] = &Group{Record: r, Admin: list.ExistInSlice(r.Id, admin), Synced: list.ExistInSlice(r.Id, synced)}
	}
	return out, nil
}
