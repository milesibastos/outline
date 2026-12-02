package policy

// This file ports server/policies/star.ts and pins.ts. Stars and pins have
// no memberships, so their abilities are plain booleans.

// StarActions are the abilities on a star, in the order Outline registers
// them.
var StarActions = []string{"read", "update", "delete"}

// PinActions are the abilities on a pin, in the order Outline registers
// them.
var PinActions = []string{"update", "delete"}

// CanStar reports whether the actor may take a StarActions action on a
// star of userID: only its owner may (isOwner).
func CanStar(a *Actor, userID string) bool { return a.ID() == userID }

// CanPin reports whether the actor may take a PinActions action on a pin of
// teamID: admins of that team may (isTeamAdmin).
func CanPin(a *Actor, teamID string) bool { return a.TeamID() == teamID && a.IsAdmin() }

// StarPolicy serializes the actor's abilities on the star id of userID.
func StarPolicy(a *Actor, id, userID string) Policy {
	return uniform(id, StarActions, CanStar(a, userID))
}

// PinPolicy serializes the actor's abilities on the pin id of teamID.
func PinPolicy(a *Actor, id, teamID string) Policy {
	return uniform(id, PinActions, CanPin(a, teamID))
}

// uniform is a policy whose actions all have the same answer.
func uniform(id string, actions []string, allowed bool) Policy {
	p := Policy{ID: id, Abilities: make(map[string]Ability, len(actions))}
	for _, action := range actions {
		p.Abilities[action] = allowed
	}
	return p
}
