package policy

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// This file ports the abilities Outline's policies register on a Team
// (server/policies/team.ts and the "create"/"list" abilities of the other
// policy files), which the web app reads from the team's policy.

// Plan is the plan every workspace is on (Team.plan), as in a self-hosted
// Outline.
const Plan = "community"

// Entitlements are the features of the Community plan (Team.entitlements,
// PlanHelper.features).
var Entitlements = []string{FeatureDocumentOwners}

// Plan features the policies check (PlanFeature in shared/types).
const (
	FeatureAuditLog         = "auditLog"
	FeatureAdvancedSecurity = "advancedSecurity"
	FeatureGroupSync        = "groupSync"
)

// TeamPreferences are the workspace preferences (TeamPreference).
var TeamPreferences = []string{
	"seamlessEdit", "publicBranding", "viewersCanExport", "membersCanInvite",
	"membersCanCreateApiKey", "membersCanDeleteAccount", "previewsInEmails",
	"commenting", "customTheme", "tocPosition", "preventDocumentEmbedding",
	"emailDisplay", "mcp", "disabledEmbeds", "personalDocs", "defaultShareExpiryDays",
}

// TeamPreferenceDefaults are the TeamPreferenceDefaults of shared/constants.ts.
// customTheme has no default.
var TeamPreferenceDefaults = map[string]any{
	"seamlessEdit":             true,
	"viewersCanExport":         true,
	"membersCanInvite":         false,
	"membersCanCreateApiKey":   true,
	"membersCanDeleteAccount":  true,
	"previewsInEmails":         true,
	"publicBranding":           false,
	"commenting":               CommentingMembers,
	"tocPosition":              "left",
	"preventDocumentEmbedding": false,
	"emailDisplay":             "members",
	"mcp":                      true,
	"disabledEmbeds":           []any{},
	"personalDocs":             true,
	"defaultShareExpiryDays":   0,
}

// TeamPreference is Team.getPreference: the team's value, else the
// default, else false.
func TeamPreference(team *core.Record, key string) any {
	var prefs map[string]any
	_ = team.UnmarshalJSONField("preferences", &prefs)
	return preference(prefs, key)
}

// TeamActions are the abilities serialized for a team, in the order
// Outline registers them.
var TeamActions = []string{
	"createApiKey", "listApiKeys", "createAttachment", "createAuthenticationProvider",
	"createCollection", "importCollection", "createPersonalCollection",
	"createComment", "listComments", "createDocument", "createEmoji",
	"createFileOperation", "createExport", "createGroup", "listGroups",
	"createImport", "listImports", "createIntegration",
	"listOAuthAuthentications", "createOAuthClient", "listOAuthClients",
	"createShare", "listShares", "read", "readTemplate", "share", "createTeam",
	"update", "delete", "audit", "externalGroupSync", "setDefaultShareExpiry",
	"createTemplate", "updateTemplate", "listUsers", "inviteUser", "addGuest",
	"readEmail", "createUserPasskey", "createWebhookSubscription", "listWebhookSubscription",
}

// TeamPolicy serializes the actor's abilities on their workspace.
// cloudHosted is env.isCloudHosted, which some abilities require.
func TeamPolicy(a *Actor, cloudHosted bool) Policy {
	p := Policy{ID: a.TeamID(), Abilities: make(map[string]Ability, len(TeamActions))}
	for _, action := range TeamActions {
		p.Abilities[action] = a.CanTeam(action, cloudHosted)
	}
	return p
}

// CanTeam reports whether the actor may take the action on their workspace.
// Nobody (a nil actor) may take none.
func (a *Actor) CanTeam(action string, cloudHosted bool) bool {
	if a == nil {
		return false
	}
	team := a.Team
	inTeam := a.isTeam(team)
	admin := inTeam && a.IsAdmin()
	member := inTeam && !a.IsGuest() && !a.IsViewer()
	suspended := !a.User.GetDateTime("suspendedAt").IsZero()
	switch action {
	case "read", "createAttachment", "createComment", "listOAuthAuthentications":
		return inTeam
	case "readTemplate":
		return member
	case "share":
		return member && team.GetBool("sharing")
	case "createTeam":
		return cloudHosted && member && (a.IsAdmin() || team.GetBool("memberTeamCreate"))
	case "update", "createAuthenticationProvider", "createGroup", "createImport", "listImports",
		"createIntegration", "createOAuthClient", "listOAuthClients", "listWebhookSubscription",
		"createFileOperation", "createExport", "importCollection":
		return admin
	case "delete", "listApiKeys":
		return cloudHosted && admin
	case "audit":
		return admin && a.Entitled(FeatureAuditLog)
	case "externalGroupSync":
		return admin && a.Entitled(FeatureGroupSync)
	case "setDefaultShareExpiry":
		return admin && a.Entitled(FeatureAdvancedSecurity)
	case "createTemplate", "updateTemplate":
		return CanCreateTemplate(a)
	case "createApiKey":
		return inTeam && !a.IsGuest() && !suspended && (a.IsAdmin() || truthy(a.Preference("membersCanCreateApiKey")))
	case "createCollection":
		return CanCreateCollection(a)
	case "createPersonalCollection":
		return CanCreatePersonalCollection(a)
	case "createDocument":
		return CanCreateDocument(a)
	case "listComments":
		return inTeam && a.Preference("commenting") != CommentingNone && a.Preference("commenting") != false
	case "createEmoji", "listGroups", "createShare", "listShares", "listUsers":
		return inTeam && !a.IsGuest()
	case "inviteUser":
		return member && (a.IsAdmin() || truthy(a.Preference("membersCanInvite")))
	case "addGuest":
		return inTeam && a.Entitled(FeatureGuests)
	case "readEmail":
		return CanReadTeamEmails(a)
	case "createUserPasskey":
		return inTeam && team.GetBool("passkeysEnabled")
	case "createWebhookSubscription":
		return admin && !suspended
	}
	return false
}

// AuthenticationProviderActions are the abilities on an authentication
// provider (server/policies/authenticationProvider.ts).
var AuthenticationProviderActions = []string{"read", "update", "delete"}

// CanAuthenticationProvider reports whether the actor may take the action
// on the provider: members of its workspace read it, admins change it.
func (a *Actor) CanAuthenticationProvider(action string, provider *core.Record) bool {
	switch action {
	case "read":
		return a.inTeam(provider)
	case "update", "delete":
		return a.isTeamAdmin(provider)
	}
	return false
}

// AuthenticationProviderPolicies serializes the actor's abilities on each
// provider.
func AuthenticationProviderPolicies(a *Actor, providers []*core.Record) []Policy {
	out := make([]Policy, len(providers))
	for i, p := range providers {
		abilities := make(map[string]Ability, len(AuthenticationProviderActions))
		for _, action := range AuthenticationProviderActions {
			abilities[action] = a.CanAuthenticationProvider(action, p)
		}
		out[i] = Policy{ID: p.Id, Abilities: abilities}
	}
	return out
}

// preference is a preference from the team's preferences, else its
// default, else false.
func preference(prefs map[string]any, key string) any {
	if v := prefs[key]; v != nil {
		return v
	}
	if v, ok := TeamPreferenceDefaults[key]; ok {
		return v
	}
	return false
}
