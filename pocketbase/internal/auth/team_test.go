package auth_test

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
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
		{"custom domain when cloud hosted", cloud, team("acme", "docs.acme.test"), "https://docs.acme.test"},
		{"subdomain when cloud hosted", cloud, team("acme", ""), "https://acme.outline.test"},
		{"no subdomain when cloud hosted", cloud, team("", ""), "https://app.outline.test"},
	} {
		if got := auth.TeamURL(tc.cfg, tc.team); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
