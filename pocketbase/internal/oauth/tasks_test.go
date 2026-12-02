package oauth_test

import (
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
)

// These tests mirror server/queues/tasks/RevokeDynamicOAuthClientsTask.test.ts
// and server/queues/processors/TeamUpdatedProcessor.test.ts. The processor
// schedules the task, so each test publishes a teams.update event and
// checks what the task revoked.

// teamUpdated publishes a teams.update event for team with the preferences
// changing from previous to attributes, and waits for the jobs it queues.
func teamUpdated(t *testing.T, f *fixture, team *core.Record, attributes, previous map[string]any) {
	t.Helper()
	publish(t, f.app, newQueue(t, f.app), events.Event{
		Name: "teams.update", TeamID: team.Id, ActorID: team.Id, ModelID: team.Id,
		Changes: &events.Changes{
			Attributes: map[string]any{"preferences": attributes},
			Previous:   map[string]any{"preferences": previous},
		},
	})
}

func mcpOff(t *testing.T, f *fixture, team *core.Record) {
	t.Helper()
	teamUpdated(t, f, team, map[string]any{"mcp": false}, map[string]any{"mcp": true})
}

func (f *fixture) codeExists(t *testing.T, code string) bool {
	t.Helper()
	n, err := f.app.CountRecords(oauth.CodesCollection, dbx.HashExp{"authorizationCodeHash": security.SHA256(code)})
	if err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestRevokeDynamicOAuthClients(t *testing.T) {
	t.Run("revokes tokens and codes held by dynamic clients", func(t *testing.T) {
		f := setup(t)
		client := f.client(t, clientOpts{team: f.team})
		g := f.grant(t, client, f.user, "", "read")
		code := f.code(t, codeOpts{client: client, user: f.user})

		mcpOff(t, f, f.team)
		if live(t, f.app, g.record) || f.codeExists(t, code) {
			t.Fatal("expected the grant and the code to be revoked")
		}
	})

	t.Run("not tokens held by user created clients", func(t *testing.T) {
		f := setup(t)
		client := f.client(t, clientOpts{team: f.team, creator: f.admin})
		g := f.grant(t, client, f.user, "", "read")

		mcpOff(t, f, f.team)
		if !live(t, f.app, g.record) {
			t.Fatal("revoked a grant of a user created client")
		}
	})

	t.Run("not tokens held by dynamic clients in another team", func(t *testing.T) {
		f := setup(t)
		client := f.client(t, clientOpts{team: f.other})
		g := f.grant(t, client, f.outsider, "", "read")

		mcpOff(t, f, f.team)
		if !live(t, f.app, g.record) {
			t.Fatal("revoked a grant of another team")
		}
	})

	t.Run("metadata document grants held only by users in the team", func(t *testing.T) {
		f := setup(t)
		client := f.client(t, clientOpts{clientID: "https://mcp.example.com/client.json"})
		inside := f.grant(t, client, f.user, "", "read")
		outside := f.grant(t, client, f.outsider, "", "read")
		code := f.code(t, codeOpts{client: client, user: f.user})

		mcpOff(t, f, f.team)
		if live(t, f.app, inside.record) || f.codeExists(t, code) {
			t.Fatal("expected the team's grant and code to be revoked")
		}
		if !live(t, f.app, outside.record) {
			t.Fatal("revoked the grant of a user in another team")
		}
	})
}

func TestTeamUpdatedProcessor(t *testing.T) {
	for name, change := range map[string][2]map[string]any{
		"not when the MCP preference is enabled": {{"mcp": true}, {"mcp": false}},
		"not for an unrelated preference change": {{"viewersCanExport": false}, {"viewersCanExport": true}},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			client := f.client(t, clientOpts{team: f.team})
			g := f.grant(t, client, f.user, "", "read")

			teamUpdated(t, f, f.team, change[0], change[1])
			if !live(t, f.app, g.record) {
				t.Fatal("revoked a grant")
			}
		})
	}
}
