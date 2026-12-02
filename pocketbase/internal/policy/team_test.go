package policy_test

import (
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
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
