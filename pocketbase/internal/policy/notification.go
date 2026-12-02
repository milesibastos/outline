package policy

import "github.com/pocketbase/pocketbase/core"

// This file ports server/policies/notification.ts and subscription.ts.

// NotificationActions are the abilities on a notification.
var NotificationActions = []string{"read", "update"}

// CanNotification is "read" or "update" on a notification: the actor's own
// notification in their workspace.
func CanNotification(a *Actor, n *core.Record) bool {
	return n != nil && n.GetString("teamId") == a.TeamID() && n.GetString("userId") == a.ID()
}

// CanSubscription is "read", "update" or "delete" on a subscription: the
// actor's own subscription.
func CanSubscription(a *Actor, s *core.Record) bool {
	return s != nil && s.GetString("userId") == a.ID()
}

// NotificationPolicy serializes the actor's abilities on a notification.
func NotificationPolicy(a *Actor, n *core.Record) Policy {
	allowed := CanNotification(a, n)
	abilities := make(map[string]Ability, len(NotificationActions))
	for _, action := range NotificationActions {
		abilities[action] = allowed
	}
	return Policy{ID: n.Id, Abilities: abilities}
}
