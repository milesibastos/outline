package checks_test

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"

	"github.com/milesibastos/outline/pocketbase/checks"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func newApp(t *testing.T) core.App {
	t.Helper()
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	checks.Register(app)
	return app
}

func save(app core.App, collection string, data map[string]any) (*core.Record, error) {
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return nil, err
	}
	r := core.NewRecord(c)
	r.Load(data)
	return r, app.Save(r)
}

func TestOAuthClientTeamOrMetadataDocument(t *testing.T) {
	app := newApp(t)
	team, err := save(app, "teams", map[string]any{"name": "Acme"})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		teamId   string
		clientId string
		valid    bool
	}{
		{"workspace client", team.Id, "abc123", true},
		{"metadata document client", "", "https://client.example/meta.json", true},
		{"workspace client with a url", team.Id, "https://other.example/meta.json", false},
		{"client without a workspace or url", "", "abc456", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := save(app, "oauth_clients", map[string]any{
				"name": "Client", "teamId": tc.teamId, "clientId": tc.clientId,
			})
			if tc.valid && err != nil {
				t.Fatalf("expected the client to save, got %v", err)
			}
			if !tc.valid && err == nil {
				t.Fatal("expected the client to be rejected")
			}
		})
	}
}

func TestPersonalCollectionPrivate(t *testing.T) {
	app := newApp(t)
	team, err := save(app, "teams", map[string]any{"name": "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	user, err := save(app, "users", map[string]any{
		"name": "Ada", "email": "ada@example.com", "teamId": team.Id,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := save(app, "collections", map[string]any{
		"name": "Mine", "teamId": team.Id, "ownerId": user.Id,
	}); err != nil {
		t.Fatalf("expected a private personal collection to save, got %v", err)
	}
	if _, err := save(app, "collections", map[string]any{
		"name": "Shared", "teamId": team.Id, "permission": "read_write",
	}); err != nil {
		t.Fatalf("expected a shared collection to save, got %v", err)
	}
	if _, err := save(app, "collections", map[string]any{
		"name": "Leaky", "teamId": team.Id, "ownerId": user.Id, "permission": "read_write",
	}); err == nil {
		t.Fatal("expected a personal collection with a permission to be rejected")
	}
}
