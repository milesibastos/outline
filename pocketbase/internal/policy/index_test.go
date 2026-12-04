package policy_test

// Ports server/policies/index.test.ts.

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestSerializeCases(t *testing.T) {
	app := testutil.App(t)

	t.Run("should serialize policy", func(t *testing.T) {
		b := build(t, app)
		user := b.user(b.team(nil), policy.RoleMember)
		check(t, policy.UserPolicies(b.actor(user), []*core.Record{user})[0].Abilities, all(true, "update", "delete"))
	})

	t.Run("should serialize domain policies on Team", func(t *testing.T) {
		b := build(t, app)
		user := b.user(b.team(nil), policy.RoleMember)
		check(t, policy.TeamPolicy(b.actor(user), false).Abilities, want{
			"readTemplate": true, "createTemplate": false, "inviteUser": true,
		})
	})
}

// The Go evaluator keeps no results between calls. An Actor memoizes only
// its team's preferences (Actor.Preference), so a preference change needs
// a new Actor. The Node cases about thrown policies and cancan's per-class
// cache have no Go counterpart: a policy cannot throw, and there is no
// cache keyed by model class.
func TestMemoizationCases(t *testing.T) {
	app := testutil.App(t)

	// nested builds a member's document in an open collection.
	nested := func(t *testing.T) (*policy.Actor, *policy.Document) {
		b := build(t, app)
		team := b.team(nil)
		user := b.user(team, policy.RoleMember)
		doc := b.document(team, nil, b.collection(team, nil, nil), nil)
		a := b.actor(user)
		loaded, err := policy.LoadDocument(app, a, doc)
		if err != nil {
			t.Fatal(err)
		}
		return a, loaded
	}

	t.Run("should not reuse results between separate can calls", func(t *testing.T) {
		a, doc := nested(t)
		if !policy.CanDocument(a, "update", doc) {
			t.Fatal("member update: got false")
		}
		a.User.Set("role", policy.RoleViewer)
		if policy.CanDocument(a, "update", doc) {
			t.Error("viewer update: got true")
		}
	})

	t.Run("should not reuse results between separate serialize calls", func(t *testing.T) {
		a, doc := nested(t)
		check(t, policy.DocumentPolicy(a, doc).Abilities, want{"update": true})
		a.User.Set("role", policy.RoleViewer)
		check(t, policy.DocumentPolicy(a, doc).Abilities, want{"update": false})
	})
}
