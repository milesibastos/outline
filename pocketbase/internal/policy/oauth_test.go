package policy_test

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Mirrors server/policies/oauthClient.test.ts.
func TestOAuthClientPolicy(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	noMCP := testutil.Save(t, app, "teams", map[string]any{"name": "No MCP", "preferences": map[string]any{"mcp": false}})
	other := testutil.Team(t, app, "Other")
	admin := testutil.User(t, app, team, "admin@acme.test", "admin")
	user := testutil.User(t, app, team, "user@acme.test", "member")
	noMCPUser := testutil.User(t, app, noMCP, "user@nomcp.test", "member")
	outsider := testutil.User(t, app, other, "user@other.test", "member")

	clients, err := app.FindCollectionByNameOrId("oauth_clients")
	if err != nil {
		t.Fatal(err)
	}
	client := func(data map[string]any) *core.Record {
		r := core.NewRecord(clients)
		r.Load(data)
		return r
	}
	actor := func(u, team *core.Record) *policy.Actor { return policy.NewActor(u, team) }

	created := client(map[string]any{"teamId": team.Id, "createdById": admin.Id})
	registered := client(map[string]any{"teamId": team.Id})
	noMCPCreated := client(map[string]any{"teamId": noMCP.Id, "createdById": noMCPUser.Id})
	noMCPRegistered := client(map[string]any{"teamId": noMCP.Id})
	cimd := client(map[string]any{"clientId": "https://mcp.example.com/client.json"})
	published := client(map[string]any{"teamId": team.Id, "createdById": admin.Id, "published": true})

	for _, tc := range []struct {
		name   string
		actor  *policy.Actor
		action string
		client *core.Record
		want   bool
	}{
		{"a client in the same team", actor(user, team), "read", created, true},
		{"a registered client when MCP is disabled", actor(noMCPUser, noMCP), "read", noMCPRegistered, false},
		{"a user created client when MCP is disabled", actor(noMCPUser, noMCP), "read", noMCPCreated, true},
		{"a registered client when MCP is enabled", actor(user, team), "read", registered, true},
		{"a metadata document client, by anyone", actor(outsider, other), "read", cimd, true},
		{"a metadata document client when MCP is disabled", actor(noMCPUser, noMCP), "read", cimd, false},
		{"another team's unpublished client", actor(outsider, other), "read", created, false},
		{"another team's published client", actor(outsider, other), "read", published, true},
		{"an admin updates a user created client", actor(admin, team), "update", created, true},
		{"an admin deletes a user created client", actor(admin, team), "delete", created, true},
		{"a member updates a client", actor(user, team), "update", created, false},
		{"an admin updates a metadata document client", actor(admin, team), "update", cimd, false},
		{"an admin updates a registered client", actor(admin, team), "update", registered, false},
	} {
		if got := policy.CanOAuthClient(tc.actor, tc.action, tc.client); got != tc.want {
			t.Errorf("%s: %s = %v, want %v", tc.name, tc.action, got, tc.want)
		}
	}

	if !policy.CanCreateOAuthClient(actor(admin, team)) || policy.CanCreateOAuthClient(actor(user, team)) ||
		!policy.CanListOAuthClients(actor(admin, team)) || policy.CanListOAuthClients(actor(user, team)) {
		t.Error("only admins create and list clients")
	}
	p := policy.OAuthClientPolicies(actor(admin, team), []*core.Record{created})
	if len(p) != 1 || p[0].Abilities["read"] != true || p[0].Abilities["update"] != true || p[0].Abilities["delete"] != true {
		t.Errorf("unexpected policies %+v", p)
	}
}
