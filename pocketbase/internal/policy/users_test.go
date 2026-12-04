package policy_test

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports server/policies/user.test.ts.
func TestUserPolicyCases(t *testing.T) {
	app := testutil.App(t)

	// readEmail builds a team with the emailDisplay preference (unset when
	// empty), an actor of the role and another member, and returns whether
	// the actor reads the member's email, or their own when self is set.
	readEmail := func(t *testing.T, display, role string, self bool) bool {
		b := build(t, app)
		team := teamWithDisplay(b, display)
		actor := b.user(team, role)
		target := b.user(team, policy.RoleMember)
		if self {
			target = actor
		}
		return policy.CanUser(b.actor(actor), "readEmail", target)
	}

	t.Run("readEmail", func(t *testing.T) {
		for _, c := range []struct {
			name, display, role string
			self, want          bool
		}{
			{"should allow user to read their own email", "", policy.RoleMember, true, true},
			{"should allow admin to read other users' emails", "", policy.RoleAdmin, false, true},
			{"should allow members to read other members' emails when emailDisplay is 'members' (default)", "", policy.RoleMember, false, true},
			{"should allow members to read other members' emails when emailDisplay is explicitly 'members'", "members", policy.RoleMember, false, true},
			{"should NOT allow members to read other members' emails when emailDisplay is 'none'", "none", policy.RoleMember, false, false},
			{"should allow user to read their own email even when emailDisplay is 'none'", "none", policy.RoleMember, true, true},
			{"should allow admin to read other users' emails even when emailDisplay is 'none'", "none", policy.RoleAdmin, false, true},
			{"should allow members to read other members' emails when emailDisplay is 'everyone'", "everyone", policy.RoleMember, false, true},
			{"should NOT allow guest users to read other users' emails when emailDisplay is 'none'", "none", policy.RoleGuest, false, false},
			{"should allow guest users to read their own email", "", policy.RoleGuest, true, true},
			{"should NOT allow viewer users to read other users' emails when emailDisplay is 'members'", "members", policy.RoleViewer, false, false},
			{"should NOT allow viewer users to read other users' emails when emailDisplay is 'none'", "none", policy.RoleViewer, false, false},

			// Kept from the earlier Go test; the Node file has no such case.
			{"should allow viewer users to read other users' emails when emailDisplay is 'everyone'", "everyone", policy.RoleViewer, false, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				if got := readEmail(t, c.display, c.role, c.self); got != c.want {
					t.Errorf("readEmail: got %v, want %v", got, c.want)
				}
			})
		}

		t.Run("should NOT allow users from different teams to read each other's emails", func(t *testing.T) {
			b := build(t, app)
			user1 := b.user(b.team(nil), policy.RoleMember)
			user2 := b.user(b.team(nil), policy.RoleMember)
			if policy.CanUser(b.actor(user1), "readEmail", user2) {
				t.Error("readEmail: got true")
			}
		})
	})

	t.Run("readEmail on team", func(t *testing.T) {
		onTeam := func(team, user *core.Record) map[string]policy.Ability {
			return policy.TeamPolicy(policy.NewActor(user, team), false).Abilities
		}
		for _, c := range []struct {
			name, display, role string
			want                bool
		}{
			{"should allow members when emailDisplay is 'members'", "", policy.RoleMember, true},
			{"should NOT allow viewers when emailDisplay is 'members'", "", policy.RoleViewer, false},
			{"should NOT allow members when emailDisplay is 'none'", "none", policy.RoleMember, false},
			{"should allow admins when emailDisplay is 'none'", "none", policy.RoleAdmin, true},
			{"should allow viewers when emailDisplay is 'everyone'", "everyone", policy.RoleViewer, true},

			// Kept from the earlier Go test; the Node file has no such cases.
			{"should allow admins when emailDisplay is 'members'", "", policy.RoleAdmin, true},
			{"should NOT allow guests when emailDisplay is 'members'", "", policy.RoleGuest, false},
			{"should NOT allow guests when emailDisplay is 'none'", "none", policy.RoleGuest, false},
			{"should NOT allow viewers when emailDisplay is 'none'", "none", policy.RoleViewer, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				b := build(t, app)
				team := teamWithDisplay(b, c.display)
				check(t, onTeam(team, b.user(team, c.role)), want{"readEmail": c.want})
			})
		}

		t.Run("should NOT allow users from a different team", func(t *testing.T) {
			b := build(t, app)
			team := b.team(nil)
			check(t, onTeam(team, b.user(b.team(nil), policy.RoleMember)), want{"readEmail": false})
		})
	})
}

// teamWithDisplay builds a team with the emailDisplay preference, unset
// when display is empty.
func teamWithDisplay(b *builder, display string) *core.Record {
	if display == "" {
		return b.team(nil)
	}
	return b.team(map[string]any{"emailDisplay": display})
}

func TestUserAbilities(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	admin := testutil.User(t, app, team, "admin@acme.test", "admin")
	member := testutil.User(t, app, team, "member@acme.test", "member")
	viewer := testutil.User(t, app, team, "viewer@acme.test", "viewer")
	guest := testutil.User(t, app, team, "guest@acme.test", "guest")
	actor := func(u *core.Record) *policy.Actor { return policy.NewActor(u, team) }

	if !policy.CanInviteUser(actor(admin)) || policy.CanInviteUser(actor(member)) || policy.CanInviteUser(actor(viewer)) {
		t.Error("expected only admins to invite by default")
	}
	team.Set("preferences", map[string]any{"membersCanInvite": true})
	if !policy.CanInviteUser(actor(member)) || policy.CanInviteUser(actor(viewer)) || policy.CanInviteUser(actor(guest)) {
		t.Error("expected members to invite when allowed")
	}
	if policy.CanAddGuest(actor(admin)) {
		t.Error("expected no guests on the Community plan")
	}
	if !policy.CanUser(actor(admin), "suspend", member) || policy.CanUser(actor(admin), "suspend", admin) {
		t.Error("expected admins to suspend others only")
	}
	if policy.CanUser(actor(admin), "update", nil) {
		t.Error("expected no abilities on a missing user")
	}
}
