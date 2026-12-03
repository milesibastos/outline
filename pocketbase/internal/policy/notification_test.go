package policy_test

// Ports server/policies/notification.test.ts.

import (
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestNotificationPolicyCases(t *testing.T) {
	app := testutil.App(t)

	t.Run("should allow the recipient to read and update", func(t *testing.T) {
		b := build(t, app)
		user := b.user(b.team(nil), policy.RoleMember)
		n := unsaved(t, app, "notifications", map[string]any{"teamId": user.GetString("teamId"), "userId": user.Id})
		check(t, policy.NotificationPolicy(b.actor(user), n).Abilities, all(true, "read", "update"))
	})

	t.Run("should not allow a recipient from another team to read or update", func(t *testing.T) {
		b := build(t, app)
		user := b.user(b.team(nil), policy.RoleMember)
		n := unsaved(t, app, "notifications", map[string]any{"teamId": b.team(nil).Id, "userId": user.Id})
		check(t, policy.NotificationPolicy(b.actor(user), n).Abilities, all(false, "read", "update"))
	})
}
