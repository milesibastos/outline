package policy

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// AccessRequestActions are the abilities on an access request
// (server/policies/accessRequest.ts).
var AccessRequestActions = []string{"read", "update", "delete"}

// CanAccessRequest reports whether the actor may read, update or delete the
// request, which all follow one rule: workspace admins and the person who
// asked may.
func (a *Actor) CanAccessRequest(request *core.Record) bool {
	return a.inTeam(request) && (a.IsAdmin() || request.GetString("userId") == a.ID())
}

// AccessRequestPolicies serializes the actor's abilities on each request.
func AccessRequestPolicies(a *Actor, requests []*core.Record) []Policy {
	out := make([]Policy, len(requests))
	for i, r := range requests {
		can := a.CanAccessRequest(r)
		abilities := make(map[string]Ability, len(AccessRequestActions))
		for _, action := range AccessRequestActions {
			abilities[action] = can
		}
		out[i] = Policy{ID: r.Id, Abilities: abilities}
	}
	return out
}
