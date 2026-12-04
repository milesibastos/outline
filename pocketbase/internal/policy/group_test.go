package policy_test

// Ports server/policies/group.test.ts.

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func groupAbilities(t *testing.T, app core.App, user, team, group *core.Record) map[string]policy.Ability {
	t.Helper()
	actor := policy.NewActor(user, team)
	g, err := policy.LoadGroup(app, actor, group)
	if err != nil {
		t.Fatal(err)
	}
	return policy.GroupPolicies(actor, []*policy.Group{g})[0].Abilities
}

func TestGroupPolicy(t *testing.T) {
	f := newFixture(t)
	newGroup := func(team, creator *core.Record) *core.Record {
		return testutil.Save(t, f.app, "groups", map[string]any{"name": "Group " + team.Id, "teamId": team.Id, "createdById": creator.Id})
	}
	admin := func(group, user *core.Record) {
		testutil.Save(t, f.app, "group_users", map[string]any{
			"groupId": group.Id, "userId": user.Id, "createdById": user.Id, "permission": policy.GroupPermissionAdmin,
		})
	}

	t.Run("allows a group admin to update", func(t *testing.T) {
		g := newGroup(f.team, f.admin)
		admin(g, f.member)
		a := groupAbilities(t, f.app, f.member, f.team, g)
		if a["update"] != true || a["read"] != true || a["delete"] != false {
			t.Fatalf("unexpected abilities: %v", a)
		}
	})

	t.Run("does not allow a group admin from another team to update", func(t *testing.T) {
		other := testutil.Team(t, f.app, "Globex")
		otherAdmin := testutil.User(t, f.app, other, "admin@globex.test", "admin")
		g := newGroup(other, otherAdmin)
		admin(g, f.member)
		if a := groupAbilities(t, f.app, f.member, f.team, g); a["update"] != false || a["read"] != false {
			t.Fatalf("unexpected abilities: %v", a)
		}
	})

	t.Run("lets workspace admins manage and guests nothing", func(t *testing.T) {
		g := newGroup(f.team, f.admin)
		if a := groupAbilities(t, f.app, f.admin, f.team, g); a["update"] != true || a["delete"] != true {
			t.Fatalf("unexpected admin abilities: %v", a)
		}
		if a := groupAbilities(t, f.app, f.member, f.team, g); a["read"] != true || a["update"] != false {
			t.Fatalf("unexpected member abilities: %v", a)
		}
		if a := groupAbilities(t, f.app, f.guest, f.team, g); a["read"] != false {
			t.Fatalf("unexpected guest abilities: %v", a)
		}
		guest := policy.NewActor(f.guest, f.team)
		if policy.CanListGroups(guest) || policy.CanCreateGroup(policy.NewActor(f.member, f.team)) || !policy.CanCreateGroup(policy.NewActor(f.admin, f.team)) {
			t.Fatal("unexpected team abilities")
		}
	})
}
