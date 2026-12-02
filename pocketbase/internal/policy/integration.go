package policy

import "github.com/pocketbase/pocketbase/core"

// IntegrationTypeLinkedAccount and IntegrationTypeEmbed are the integration
// types the policies treat specially (IntegrationType in
// shared/types/integrations.ts).
const (
	IntegrationTypeLinkedAccount = "linkedAccount"
	IntegrationTypeEmbed         = "embed"
)

// IntegrationActions are the abilities on an integration
// (server/policies/integration.ts).
var IntegrationActions = []string{"read", "update", "delete"}

// CanCreateIntegration is "createIntegration" on the actor's team.
func CanCreateIntegration(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() }

// CanIntegration reports whether the actor may take the action on the
// integration. A linked account belongs to the user who linked it; other
// integrations are the workspace's, and guests only see embeds.
func CanIntegration(a *Actor, action string, i *core.Record) bool {
	if !a.inTeam(i) {
		return false
	}
	owner := i.GetString("userId") == a.ID()
	linked := i.GetString("type") == IntegrationTypeLinkedAccount
	switch action {
	case "read":
		if linked {
			return owner
		}
		return !a.IsGuest() || i.GetString("type") == IntegrationTypeEmbed
	case "update", "delete":
		return !a.IsGuest() && !a.IsViewer() && (a.IsAdmin() || owner && linked)
	}
	return false
}

// IntegrationPolicies serializes the actor's abilities on each integration.
func IntegrationPolicies(a *Actor, integrations []*core.Record) []Policy {
	out := make([]Policy, len(integrations))
	for i, rec := range integrations {
		abilities := make(map[string]Ability, len(IntegrationActions))
		for _, action := range IntegrationActions {
			abilities[action] = CanIntegration(a, action, rec)
		}
		out[i] = Policy{ID: rec.Id, Abilities: abilities}
	}
	return out
}
