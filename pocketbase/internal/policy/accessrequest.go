package policy

import (
	"slices"

	"github.com/pocketbase/pocketbase/core"
)

// AccessRequestActions are the abilities on an access request
// (server/policies/accessRequest.ts).
var AccessRequestActions = []string{"read", "update", "delete"}

// CanAccessRequest reports whether the actor may take the action on the
// request: workspace admins and the person who asked may.
func (a *Actor) CanAccessRequest(action string, request *core.Record) bool {
	if !slices.Contains(AccessRequestActions, action) {
		return false
	}
	return a.inTeam(request) && (a.IsAdmin() || request.GetString("userId") == a.ID())
}

// AccessRequestPolicies serializes the actor's abilities on each request.
func AccessRequestPolicies(a *Actor, requests []*core.Record) []Policy {
	out := make([]Policy, len(requests))
	for i, r := range requests {
		abilities := make(map[string]Ability, len(AccessRequestActions))
		for _, action := range AccessRequestActions {
			abilities[action] = a.CanAccessRequest(action, r)
		}
		out[i] = Policy{ID: r.Id, Abilities: abilities}
	}
	return out
}

// CanReadUser is "read" on a user: a member of the same workspace.
func (a *Actor) CanReadUser(u *core.Record) bool { return a.canUser("read", u) }
