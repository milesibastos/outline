package policy_test

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Expectations follow server/policies/team.ts and the team abilities of
// the other policies, for a workspace on the Community plan.
func TestTeamPolicy(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name        string
		actor       *policy.Actor
		cloudHosted bool
		want        map[string]bool
	}{
		{"admin", policy.NewActor(f.admin, f.team), false, map[string]bool{
			"read": true, "update": true, "delete": false, "createTeam": false, "audit": false,
			"externalGroupSync": false, "setDefaultShareExpiry": false, "createGroup": true,
			"inviteUser": true, "addGuest": false, "createExport": true, "listApiKeys": false,
		}},
		{"admin in the cloud", policy.NewActor(f.admin, f.team), true, map[string]bool{
			"delete": true, "createTeam": true, "listApiKeys": true,
		}},
		{"member", policy.NewActor(f.member, f.team), true, map[string]bool{
			"read": true, "update": false, "delete": false, "createTeam": true, "share": true,
			"createCollection": true, "inviteUser": false, "createApiKey": true, "createGroup": false,
			"listUsers": true, "createDocument": true, "readTemplate": true,
		}},
		{"viewer", policy.NewActor(f.viewer, f.team), true, map[string]bool{
			"createTeam": false, "share": false, "createCollection": false, "createDocument": false, "listUsers": true,
		}},
		{"guest", policy.NewActor(f.guest, f.team), false, map[string]bool{
			"read": true, "listUsers": false, "createApiKey": false, "createShare": false,
		}},
	}
	for _, c := range cases {
		p := policy.TeamPolicy(c.actor, c.cloudHosted)
		if p.ID != f.team.Id || len(p.Abilities) != len(policy.TeamActions) {
			t.Fatalf("%s: unexpected policy %v", c.name, p)
		}
		for action, want := range c.want {
			if p.Abilities[action] != want {
				t.Errorf("%s: %s = %v, want %v", c.name, action, p.Abilities[action], want)
			}
		}
	}
}

// Ports server/policies/team.test.ts. setSelfHosted is cloudHosted false.
func TestTeamPolicyCases(t *testing.T) {
	app := testutil.App(t)
	teamAbilities := func(b *builder, user *core.Record, cloudHosted bool) map[string]policy.Ability {
		return policy.TeamPolicy(b.actor(user), cloudHosted).Abilities
	}

	t.Run("should allow reading only", func(t *testing.T) {
		b := build(t, app)
		check(t, teamAbilities(b, b.user(b.team(nil), policy.RoleMember), false), want{
			"read": true, "createTeam": false, "createAttachment": true, "createCollection": true,
			"createTemplate": false, "createGroup": false, "createIntegration": false,
		})
	})

	t.Run("should allow admins to manage", func(t *testing.T) {
		b := build(t, app)
		w := all(true, "read", "createAttachment", "createCollection", "createTemplate", "createGroup", "createIntegration")
		w["createTeam"] = false
		check(t, teamAbilities(b, b.user(b.team(nil), policy.RoleAdmin), false), w)
	})

	t.Run("should allow creation on hosted envs", func(t *testing.T) {
		b := build(t, app)
		check(t, teamAbilities(b, b.user(b.team(nil), policy.RoleAdmin), true), all(true,
			"read", "createTeam", "createAttachment", "createCollection", "createTemplate", "createGroup", "createIntegration"))
	})

	t.Run("should not allow creation from another team", func(t *testing.T) {
		b := build(t, app)
		team := testutil.Save(t, app, "teams", map[string]any{"name": "Team", "memberTeamCreate": true})
		admin := b.user(b.team(nil), policy.RoleAdmin)
		if policy.NewActor(admin, team).CanTeam("createTeam", true) {
			t.Error("createTeam: got true")
		}
	})

	for _, c := range []struct {
		describe, action string
		allowed          map[string]bool
	}{
		{"read template", "readTemplate", map[string]bool{policy.RoleAdmin: true, policy.RoleMember: true}},
		{"create template", "createTemplate", map[string]bool{policy.RoleAdmin: true}},
		{"update template", "updateTemplate", map[string]bool{policy.RoleAdmin: true}},
	} {
		t.Run(c.describe, func(t *testing.T) {
			for _, role := range roles {
				t.Run("check permission for "+role, func(t *testing.T) {
					b := build(t, app)
					check(t, teamAbilities(b, b.user(b.team(nil), role), true), want{c.action: c.allowed[role]})
				})
			}
		})
	}
}
