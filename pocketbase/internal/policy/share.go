package policy

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// This file ports server/policies/share.ts. The team abilities on shares
// (createShare, listShares, share) are in team.go.

// ShareActions are the abilities on a share, in the order Outline
// registers them.
var ShareActions = []string{"read", "update", "revoke"}

// Share is a share with what its policies need, as the
// withCollectionPermissions scope loads it: the collection or document it
// shares with the actor's memberships, nil when there is none or it is
// deleted.
type Share struct {
	*core.Record
	Collection *Collection
	Document   *Document
}

// ShareAbility is cancan's can() for an action on a share.
func ShareAbility(a *Actor, action string, s *Share) Ability {
	return newEvaluator(a).share(action, s)
}

// CanShare reports whether the actor may take the action on s.
func CanShare(a *Actor, action string, s *Share) bool {
	return Allowed(ShareAbility(a, action, s))
}

// SharePolicies serializes the actor's abilities on each share: none for
// nobody (presentPolicies without a user).
func SharePolicies(a *Actor, shares []*Share) []Policy {
	if a == nil {
		return []Policy{}
	}
	ev := newEvaluator(a)
	out := make([]Policy, len(shares))
	for i, s := range shares {
		p := Policy{ID: s.Id, Abilities: make(map[string]Ability, len(ShareActions))}
		for _, action := range ShareActions {
			p.Abilities[action] = ev.share(action, s)
		}
		out[i] = p
	}
	return out
}

func (ev *evaluator) share(action string, s *Share) Ability {
	if s == nil || ev.a == nil {
		return false
	}
	a := ev.a
	member := a.inTeam(s.Record) && !a.IsGuest()
	switch action {
	case "read":
		return member
	case "update":
		if !member || a.IsViewer() {
			return false
		}
		return flatten(or(ev.collection("share", s.Collection), ev.document("share", s.Document)))
	case "revoke":
		return member && !a.IsViewer() && (a.IsAdmin() || s.GetString("userId") == a.ID())
	}
	return false
}
