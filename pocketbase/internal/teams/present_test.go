package teams_test

import (
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// Ported from server/presenters/publicTeam.ts and availableTeam.ts.
func TestPublicAndAvailableTeam(t *testing.T) {
	f := setup(t, false)
	f.team.Set("avatarUrl", "https://example.com/avatar.png")
	f.team.Set("preferences", map[string]any{"tocPosition": "right", "customTheme": map[string]any{"accent": "#ff0000"}})

	hidden := present.PublicTeam(f.team, false)
	if len(hidden) != 1 || hidden["tocPosition"] != "right" {
		t.Fatalf("expected only the table of contents position, got %v", hidden)
	}
	public := present.PublicTeam(f.team, true)
	if public["name"] != "Acme" || public["avatarUrl"] != "https://example.com/avatar.png" || public["customTheme"] == nil {
		t.Fatalf("expected the branding, got %v", public)
	}

	available := present.AvailableTeam(f.team, "https://acme.outline.test", true)
	if available["id"] != f.team.Id || available["name"] != "Acme" || available["url"] != "https://acme.outline.test" || available["isSignedIn"] != true {
		t.Fatalf("unexpected available team %v", available)
	}
}
