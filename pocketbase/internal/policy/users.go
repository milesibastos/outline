package policy

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// FeatureGuests is PlanFeature.Guests, which the Community plan does not
// include, so self-hosted teams cannot add guests (teamHasEntitlement).
const FeatureGuests = "guests"

// CanUser reports whether the actor may take the action on a user
// (server/policies/user.ts).
func CanUser(a *Actor, action string, u *core.Record) bool {
	return u != nil && a.canUser(action, u)
}

// IsRoleLower is UserRoleHelper.isRoleLower.
func IsRoleLower(role, other string) bool { return !RoleAtLeast(role, other) }

// CanInviteUser is "inviteUser" on the actor's team: members and admins
// invite, members only when the team lets them (membersCanInvite).
func CanInviteUser(a *Actor) bool {
	return a.isTeam(a.Team) && !a.IsGuest() && !a.IsViewer() &&
		(a.IsAdmin() || truthy(a.Preference("membersCanInvite")))
}

// CanAddGuest is "addGuest" on the actor's team.
func CanAddGuest(a *Actor) bool { return a.isTeam(a.Team) && a.Entitled(FeatureGuests) }

// CanUpdateTeam is "update" on the actor's team (server/policies/team.ts).
func CanUpdateTeam(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() }

// CanReadTeamEmails is "readEmail" on the actor's team: whether the actor
// may read the emails of the team's users, by its emailDisplay preference.
func CanReadTeamEmails(a *Actor) bool {
	return a.isTeam(a.Team) && a.readsTeamEmails()
}

// readsTeamEmails is the emailDisplay half of "readEmail": whether the
// team's preference shows its users' emails to the actor's role.
func (a *Actor) readsTeamEmails() bool {
	switch a.Preference("emailDisplay") {
	case "none":
		return a.IsAdmin()
	case "members":
		return a.IsAdmin() || a.role() == RoleMember
	}
	return true
}

// MembershipActions are the abilities on a user membership
// (server/policies/userMembership.ts).
var MembershipActions = []string{"update", "delete"}

// CanManageMembership is "update" and "delete" on a user_permissions record
// whose user is member: the member themselves, or an admin of their team.
func CanManageMembership(a *Actor, m, member *core.Record) bool {
	return a.inTeam(member) && (m.GetString("userId") == a.ID() || a.IsAdmin())
}

// MembershipPolicies serializes the actor's abilities on memberships of
// one user, member.
func MembershipPolicies(a *Actor, ms []*core.Record, member *core.Record) []Policy {
	out := make([]Policy, len(ms))
	for i, m := range ms {
		allowed := CanManageMembership(a, m, member)
		abilities := make(map[string]Ability, len(MembershipActions))
		for _, action := range MembershipActions {
			abilities[action] = allowed
		}
		out[i] = Policy{ID: m.Id, Abilities: abilities}
	}
	return out
}
