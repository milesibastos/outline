package policy

import (
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// This file ports server/policies/oauthClient.ts and oauthAuthentication.ts.

// OAuthClientActions are the abilities serialized for an OAuth client.
var OAuthClientActions = []string{"read", "update", "delete"}

// OAuthAuthenticationActions are the abilities serialized for an OAuth
// authentication.
var OAuthAuthenticationActions = []string{"read", "delete"}

// CanCreateOAuthClient is "createOAuthClient" on the actor's team.
func CanCreateOAuthClient(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() }

// CanListOAuthClients is "listOAuthClients" on the actor's team.
func CanListOAuthClients(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() }

// CanOAuthClient reports whether the actor may take the action on an
// oauth_clients record. Clients no user created (dynamic registration and
// metadata documents) only serve MCP, so they become unreachable when the
// team turns MCP off, and only their registration may change them.
func CanOAuthClient(a *Actor, action string, c *core.Record) bool {
	if c == nil {
		return false
	}
	mcpClient := c.GetString("createdById") == ""
	switch action {
	case "read":
		cimd := strings.HasPrefix(c.GetString("clientId"), "https://")
		return (a.inTeam(c) || c.GetBool("published") || cimd) && (!mcpClient || a.mcpEnabled())
	case "update", "delete":
		return a.isTeamAdmin(c) && !mcpClient
	}
	return false
}

// OAuthClientPolicies serializes the actor's abilities on each client.
func OAuthClientPolicies(a *Actor, clients []*core.Record) []Policy {
	return oauthPolicies(clients, OAuthClientActions, func(action string, c *core.Record) bool {
		return CanOAuthClient(a, action, c)
	})
}

// CanOAuthAuthentication reports whether the actor may read or delete an
// oauth_authentications record: only its own.
func CanOAuthAuthentication(a *Actor, _ string, auth *core.Record) bool {
	return auth != nil && auth.GetString("userId") == a.ID()
}

// OAuthAuthenticationPolicies serializes the actor's abilities on each
// authentication.
func OAuthAuthenticationPolicies(a *Actor, auths []*core.Record) []Policy {
	return oauthPolicies(auths, OAuthAuthenticationActions, func(action string, r *core.Record) bool {
		return CanOAuthAuthentication(a, action, r)
	})
}

// mcpEnabled is the team's MCP preference, on unless turned off.
func (a *Actor) mcpEnabled() bool { return a.Preference("mcp") != false }

// MCPEnabled is the MCP preference of team, which clients that only serve
// MCP need.
func MCPEnabled(team *core.Record) bool { return NewActor(nil, team).mcpEnabled() }

func oauthPolicies(records []*core.Record, actions []string, can func(string, *core.Record) bool) []Policy {
	out := make([]Policy, len(records))
	for i, r := range records {
		abilities := make(map[string]Ability, len(actions))
		for _, action := range actions {
			abilities[action] = can(action, r)
		}
		out[i] = Policy{ID: r.Id, Abilities: abilities}
	}
	return out
}
