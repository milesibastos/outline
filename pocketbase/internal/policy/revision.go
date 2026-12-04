package policy

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// This file ports server/policies/revision.ts. Reading a revision is the
// listRevisions ability on its document, which the caller checks first.

// RevisionActions are the abilities serialized for a revision.
var RevisionActions = []string{"update", "delete"}

// RevisionPolicies serializes the actor's abilities on each revision.
func RevisionPolicies(a *Actor, revisions []*core.Record) []Policy {
	out := make([]Policy, len(revisions))
	for i, r := range revisions {
		abilities := make(map[string]Ability, len(RevisionActions))
		for _, action := range RevisionActions {
			abilities[action] = CanRevision(a, action, r)
		}
		out[i] = Policy{ID: r.Id, Abilities: abilities}
	}
	return out
}

// CanRevision reports whether the actor may take the action on the
// revision: its author or an admin may rename it, and only admins delete.
func CanRevision(a *Actor, action string, r *core.Record) bool {
	switch action {
	case "update":
		return a.ID() == r.GetString("userId") || a.IsAdmin()
	case "delete":
		return a.IsAdmin()
	}
	return false
}
