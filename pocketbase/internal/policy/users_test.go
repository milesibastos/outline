package policy_test

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// server/policies/user.test.ts: readEmail on a user and on a team.
func TestReadEmail(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	admin := testutil.User(t, app, team, "admin@acme.test", "admin")
	member := testutil.User(t, app, team, "member@acme.test", "member")
	other := testutil.User(t, app, team, "other@acme.test", "member")
	viewer := testutil.User(t, app, team, "viewer@acme.test", "viewer")
	guest := testutil.User(t, app, team, "guest@acme.test", "guest")
	stranger := testutil.User(t, app, testutil.Team(t, app, "Other"), "stranger@other.test", "admin")

	withDisplay := func(display string) *core.Record {
		t := team.Fresh()
		if display != "" {
			t.Set("preferences", map[string]any{"emailDisplay": display})
		}
		return t
	}
	cases := []struct {
		display      string
		actor, user  *core.Record
		onUser, team bool
	}{
		// The default is "members".
		{"", member, member, true, true},
		{"", admin, member, true, true},
		{"", member, other, true, true},
		{"members", member, other, true, true},
		{"members", viewer, other, false, false},
		{"none", member, other, false, false},
		{"none", member, member, true, false},
		{"none", admin, other, true, true},
		{"none", guest, other, false, false},
		{"", guest, guest, true, false},
		{"none", viewer, other, false, false},
		{"everyone", member, other, true, true},
		{"everyone", viewer, other, true, true},
	}
	for _, c := range cases {
		a := policy.NewActor(c.actor, withDisplay(c.display))
		if got := policy.CanUser(a, "readEmail", c.user); got != c.onUser {
			t.Errorf("emailDisplay %q: %s reading %s: got %v", c.display, c.actor.GetString("email"), c.user.GetString("email"), got)
		}
		if got := policy.CanReadTeamEmails(a); got != c.team {
			t.Errorf("emailDisplay %q: %s on the team: got %v", c.display, c.actor.GetString("email"), got)
		}
	}

	// Users of another team read neither.
	a := policy.NewActor(stranger, nil)
	if policy.CanUser(a, "readEmail", member) || policy.CanReadTeamEmails(policy.NewActor(stranger, team)) {
		t.Error("expected another team's users not to read emails")
	}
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
