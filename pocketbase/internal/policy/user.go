package policy

import "github.com/pocketbase/pocketbase/core"

// UserActions are the abilities serialized for a user (server/policies/user.ts).
var UserActions = []string{
	"read", "update", "readDetails", "listApiKeys", "readEmail", "delete",
	"activate", "suspend", "promote", "demote", "resendInvite",
}

// UserPolicies serializes the actor's abilities on each user.
func UserPolicies(a *Actor, users []*core.Record) []Policy {
	out := make([]Policy, len(users))
	for i, u := range users {
		abilities := make(map[string]Ability, len(UserActions))
		for _, action := range UserActions {
			abilities[action] = a.canUser(action, u)
		}
		out[i] = Policy{ID: u.Id, Abilities: abilities}
	}
	return out
}

// CanListUsers is the listUsers ability on the actor's team.
func CanListUsers(a *Actor) bool { return !a.IsGuest() }

// CanReadUserDetails is "readDetails" on a user: themselves or an admin of
// their team.
func CanReadUserDetails(a *Actor, u *core.Record) bool {
	return u != nil && a.canUser("readDetails", u)
}

// CanReadUser is "read" on a user: one of the actor's team.
func CanReadUser(a *Actor, u *core.Record) bool { return u != nil && a.canUser("read", u) }

// CanReadUserEmail is "readEmail" on a user, by the team's emailDisplay
// preference.
func CanReadUserEmail(a *Actor, u *core.Record) bool { return u != nil && a.canUser("readEmail", u) }

// CanReadGroup is "read" on a group (server/policies/group.ts): a group of
// the actor's team, for members and above.
func CanReadGroup(a *Actor, g *core.Record) bool {
	return g != nil && g.GetString("teamId") == a.TeamID() && !a.IsGuest()
}

// canUser answers server/policies/user.ts for a user target.
func (a *Actor) canUser(action string, u *core.Record) bool {
	sameTeam := u.GetString("teamId") == a.TeamID()
	teamAdmin := sameTeam && a.IsAdmin()
	self := u.Id == a.ID()
	suspended := !u.GetDateTime("suspendedAt").IsZero()
	switch action {
	case "read":
		return sameTeam
	case "update", "readDetails", "listApiKeys":
		return teamAdmin || self
	case "readEmail":
		if self {
			return true
		}
		if !sameTeam {
			return false
		}
		switch a.Preference("emailDisplay") {
		case "none":
			return a.IsAdmin()
		case "members":
			return a.IsAdmin() || a.role() == RoleMember
		}
		return true
	case "delete":
		return teamAdmin || self && a.Preference("membersCanDeleteAccount") == true
	case "activate", "suspend":
		return teamAdmin && !self
	case "promote":
		return teamAdmin && u.GetString("role") != RoleAdmin && !suspended && !self
	case "demote":
		return teamAdmin && !suspended && !self
	case "resendInvite":
		// User.isInvited: never signed in.
		return teamAdmin && u.GetDateTime("lastActiveAt").IsZero()
	}
	return false
}
