package auth_test

import (
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestTeamURL(t *testing.T) {
	team := func(subdomain, domain string) *core.Record {
		rec := core.NewRecord(core.NewBaseCollection("teams"))
		rec.Set("subdomain", subdomain)
		rec.Set("domain", domain)
		return rec
	}
	selfHosted := auth.Config{URL: "https://outline.test:8443"}
	cloud := auth.Config{URL: "https://app.outline.test", CloudHosted: true}
	for _, tc := range []struct {
		name string
		cfg  auth.Config
		team *core.Record
		want string
	}{
		{"URL setting", selfHosted, team("acme", ""), "https://outline.test:8443"},
		{"custom domain keeps the port", selfHosted, team("acme", "docs.acme.test"), "https://docs.acme.test:8443"},
		{"custom domain without the default port", auth.Config{URL: "https://outline.test:443"}, team("acme", "docs.acme.test"), "https://docs.acme.test"},
		{"custom domain without a URL setting", auth.Config{}, team("acme", "docs.acme.test"), ""},
		{"internationalized custom domain as it is", selfHosted, team("acme", "dócs.acme.test"), "https://dócs.acme.test:8443"},
		{"custom domain when cloud hosted", cloud, team("acme", "docs.acme.test"), "https://docs.acme.test"},
		{"subdomain when cloud hosted", cloud, team("acme", ""), "https://acme.outline.test"},
		{"no subdomain when cloud hosted", cloud, team("", ""), "https://app.outline.test"},
	} {
		if got := auth.TeamURL(tc.cfg, tc.team); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Self-hosted, of workspaces created in the same millisecond the last
// created is the newest.
func TestTeamForHostOfWorkspacesCreatedTogether(t *testing.T) {
	app := testutil.App(t)
	first := testutil.Team(t, app, "First")
	last := testutil.Team(t, app, "Last")
	at := dbx.Params{"createdAt": "2000-01-01 00:00:00.000Z"}
	if _, err := app.DB().Update("teams", at, dbx.In("id", first.Id, last.Id)).Execute(); err != nil {
		t.Fatal(err)
	}
	team, err := auth.TeamForHost(app, auth.Config{URL: "http://outline.test"}, "outline.test")
	if err != nil || team == nil || team.Id != last.Id {
		t.Fatalf("expected the last workspace, got %v, %v", team, err)
	}
}
