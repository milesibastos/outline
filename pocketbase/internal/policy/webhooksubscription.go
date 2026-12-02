package policy

// CanCreateWebhookSubscription is "createWebhookSubscription" on the actor's
// team (server/policies/webhookSubscription.ts): admins who are not
// suspended.
func CanCreateWebhookSubscription(a *Actor) bool {
	return a.isTeam(a.Team) && a.IsAdmin() && !a.isSuspended()
}
