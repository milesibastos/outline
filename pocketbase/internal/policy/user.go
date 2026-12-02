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

// CanReadEmails is the readEmail ability on the actor's team: whether the
// actor may read the emails of its users.
func CanReadEmails(a *Actor) bool {
	switch a.Preference("emailDisplay") {
	case "none":
		return a.IsAdmin()
	case "members":
		return a.IsAdmin() || a.role() == RoleMember
	}
	return true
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
		return sameTeam && CanReadEmails(a)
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
