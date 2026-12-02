// Package testutil boots a PocketBase app with Outline's schema for tests,
// and creates records with Outline's column defaults.
package testutil

import (
	"testing"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"

	_ "github.com/milesibastos/outline/pocketbase/migrations"
	"github.com/milesibastos/outline/pocketbase/records"
)

// App boots a migrated app in a temporary directory.
func App(t testing.TB) core.App {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	return app
}

// Save creates a record of collection with Outline's defaults and data.
func Save(t testing.TB, app core.App, collection string, data map[string]any) *core.Record {
	t.Helper()
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		t.Fatal(err)
	}
	r := records.New(c)
	r.Load(data)
	if err := app.Save(r); err != nil {
		t.Fatalf("save %s: %v", collection, err)
	}
	return r
}

// Team creates a workspace.
func Team(t testing.TB, app core.App, name string) *core.Record {
	return Save(t, app, "teams", map[string]any{"name": name})
}

// User creates a user of team with a role (admin, member, viewer, guest).
func User(t testing.TB, app core.App, team *core.Record, email, role string) *core.Record {
	return Save(t, app, "users", map[string]any{"name": email, "email": email, "teamId": team.Id, "role": role})
}
