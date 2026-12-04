package auth

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func TestTeamURL(t *testing.T) {
	team := core.NewRecord(core.NewBaseCollection("teams"))
	selfHosted := Config{URL: "https://docs.example.com:8443"}
	hosted := Config{URL: "https://app.example.com", CloudHosted: true}

	if got := TeamURL(selfHosted, team); got != "https://docs.example.com:8443" {
		t.Fatalf("unexpected self-hosted url %q", got)
	}
	team.Set("subdomain", "acme")
	if got := TeamURL(hosted, team); got != "https://acme.example.com" {
		t.Fatalf("unexpected subdomain url %q", got)
	}
	team.Set("domain", "wiki.acme.test")
	if got := TeamURL(selfHosted, team); got != "https://wiki.acme.test:8443" {
		t.Fatalf("unexpected custom domain url %q", got)
	}

	for raw, want := range map[string]bool{
		"https://wiki.acme.test/doc/x":      true,
		"http://user@WIKI.acme.test.:80/x":  true,
		"https://docs.example.com:8443/doc": false,
		"":                                  false,
	} {
		if got := IsTeamURL(selfHosted, team, raw); got != want {
			t.Errorf("%q: got %v", raw, got)
		}
	}
	if !IsCustomDomain(hosted, "wiki.acme.test") || IsCustomDomain(hosted, "acme.example.com") {
		t.Fatal("unexpected custom domain check")
	}
}
