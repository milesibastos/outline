package present

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// TeamInfo is what presentTeam reads beyond the team record.
type TeamInfo struct {
	// URL is Team.url.
	URL string
	// EmailEnabled is EMAIL_ENABLED, which Team.emailSigninEnabled needs.
	EmailEnabled bool
	// AllowedDomains are the names of the team's domains, or nil when they
	// were not loaded, which leaves allowedDomains out.
	AllowedDomains []string
}

// Team is presentTeam.
func Team(team *core.Record, info TeamInfo) map[string]any {
	out := map[string]any{
		"id":                     team.Id,
		"name":                   team.GetString("name"),
		"description":            Nullable(team.GetString("description")),
		"avatarUrl":              avatarURL(team.GetString("avatarUrl")),
		"sharing":                team.GetBool("sharing"),
		"memberCollectionCreate": team.GetBool("memberCollectionCreate"),
		"memberTeamCreate":       team.GetBool("memberTeamCreate"),
		"defaultCollectionId":    Nullable(team.GetString("defaultCollectionId")),
		"documentEmbeds":         team.GetBool("documentEmbeds"),
		"guestSignin":            team.GetBool("guestSignin") && info.EmailEnabled,
		"passkeysEnabled":        team.GetBool("passkeysEnabled"),
		"subdomain":              Nullable(team.GetString("subdomain")),
		"domain":                 Nullable(team.GetString("domain")),
		"url":                    info.URL,
		"defaultUserRole":        team.GetString("defaultUserRole"),
		"inviteRequired":         team.GetBool("inviteRequired"),
		"preferences":            teamPreferences(team),
		"guidanceMCP":            Nullable(team.GetString("guidanceMCP")),
		"plan":                   policy.Plan,
		"entitlements":           policy.Entitlements,
	}
	if info.AllowedDomains != nil {
		out["allowedDomains"] = info.AllowedDomains
	}
	return out
}

// teamPreferences are the team's preferences without unrecognized keys, so
// that clients can send the object back, or null when it has none.
func teamPreferences(team *core.Record) any {
	if JSON(team, "preferences") == nil {
		return nil
	}
	var prefs map[string]any
	_ = team.UnmarshalJSONField("preferences", &prefs)
	out := map[string]any{}
	for _, key := range policy.TeamPreferences {
		if v, ok := prefs[key]; ok {
			out[key] = v
		}
	}
	return out
}

// TeamPreference is Team.getPreference: the team's value, else the default.
func TeamPreference(team *core.Record, key string) any {
	var prefs map[string]any
	_ = team.UnmarshalJSONField("preferences", &prefs)
	if v := prefs[key]; v != nil {
		return v
	}
	if v, ok := policy.TeamPreferenceDefaults[key]; ok {
		return v
	}
	return false
}

// PublicTeam is presentPublicTeam: the branding a public share shows when
// it is public, and the table of contents position.
func PublicTeam(team *core.Record, isBrandingPublic bool) map[string]any {
	out := map[string]any{"tocPosition": TeamPreference(team, "tocPosition")}
	if isBrandingPublic {
		out["name"] = team.GetString("name")
		out["avatarUrl"] = avatarURL(team.GetString("avatarUrl"))
		out["customTheme"] = TeamPreference(team, "customTheme")
	}
	return out
}

// AvailableTeam is presentAvailableTeam, for the workspace switcher. url is
// Team.url.
func AvailableTeam(team *core.Record, url string, isSignedIn bool) map[string]any {
	return map[string]any{
		"id":         team.Id,
		"name":       team.GetString("name"),
		"avatarUrl":  avatarURL(team.GetString("avatarUrl")),
		"url":        url,
		"isSignedIn": isSignedIn,
	}
}

// AuthenticationProvider is presentAuthenticationProvider.
func AuthenticationProvider(p *core.Record) map[string]any {
	out := map[string]any{
		"id":          p.Id,
		"name":        p.GetString("name"),
		"providerId":  p.GetString("providerId"),
		"createdAt":   Time(p.GetDateTime("createdAt")),
		"isEnabled":   p.GetBool("enabled"),
		"isConnected": true,
	}
	if settings := JSON(p, "settings"); settings != nil {
		out["settings"] = settings
	}
	return out
}
