package policy_test

// Ports server/policies/emoji.test.ts.

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestEmojiPolicyCases(t *testing.T) {
	app := testutil.App(t)
	emojiAbilities := func(b *builder, user, emoji *core.Record) map[string]policy.Ability {
		return policy.EmojiPolicies(b.actor(user), []*core.Record{emoji})[0].Abilities
	}

	t.Run("should allow members to create emoji", func(t *testing.T) {
		b := build(t, app)
		check(t, policy.TeamPolicy(b.actor(b.user(b.team(nil), policy.RoleMember)), false).Abilities, want{"createEmoji": true})
	})

	t.Run("should not allow guests to create emoji", func(t *testing.T) {
		b := build(t, app)
		check(t, policy.TeamPolicy(b.actor(b.user(b.team(nil), policy.RoleGuest)), false).Abilities, want{"createEmoji": false})
	})

	t.Run("should allow the owner to update and delete", func(t *testing.T) {
		b := build(t, app)
		team := b.team(nil)
		user := b.user(team, policy.RoleMember)
		emoji := unsaved(t, app, "emojis", map[string]any{"teamId": team.Id, "createdById": user.Id})
		check(t, emojiAbilities(b, user, emoji), all(true, "update", "delete"))
	})

	t.Run("should not allow an owner from another team to update or delete", func(t *testing.T) {
		b := build(t, app)
		user := b.user(b.team(nil), policy.RoleMember)
		emoji := unsaved(t, app, "emojis", map[string]any{"teamId": b.team(nil).Id, "createdById": user.Id})
		check(t, emojiAbilities(b, user, emoji), all(false, "update", "delete"))
	})
}
