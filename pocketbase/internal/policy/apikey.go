package policy

// CanCreateAPIKey is "createApiKey" on the actor's team
// (server/policies/apiKey.ts): admins, and members and viewers unless the
// team turned off membersCanCreateApiKey; never guests or suspended users.
func CanCreateAPIKey(a *Actor) bool {
	return a.isTeam(a.Team) && !a.IsGuest() && !a.isSuspended() &&
		(a.IsAdmin() || a.Preference("membersCanCreateApiKey") != false)
}

// isSuspended is User.isSuspended: the user or their workspace is suspended.
func (a *Actor) isSuspended() bool {
	return !a.User.GetDateTime("suspendedAt").IsZero() || (a.Team != nil && !a.Team.GetDateTime("suspendedAt").IsZero())
}
