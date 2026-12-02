package policy

import "github.com/pocketbase/pocketbase/core"

// CanCreateWebhookSubscription is "createWebhookSubscription" on the actor's
// team (server/policies/webhookSubscription.ts).
func CanCreateWebhookSubscription(a *Actor) bool {
	return a.isTeam(a.Team) && a.IsAdmin() && a.User.GetDateTime("suspendedAt").IsZero()
}

// CanListWebhookSubscriptions is "listWebhookSubscription" on the actor's
// team.
func CanListWebhookSubscriptions(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() }

// CanWebhookSubscription is "read", "update" and "delete" on a webhook
// subscription: its team's admins.
func CanWebhookSubscription(a *Actor, s *core.Record) bool { return a.isTeamAdmin(s) }
