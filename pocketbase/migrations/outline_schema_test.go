package migrations_test

import (
	"testing"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"

	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func newApp(t *testing.T) core.App {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	return app
}

func save(t *testing.T, app core.App, collection string, data map[string]any) *core.Record {
	t.Helper()
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(c)
	r.Load(data)
	if err := app.Save(r); err != nil {
		t.Fatalf("save %s: %v", collection, err)
	}
	return r
}

func TestOutlineSchema(t *testing.T) {
	app := newApp(t)

	collections, err := app.FindAllCollections(core.CollectionTypeBase)
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, c := range collections {
		if !c.System {
			got++
		}
	}
	if got != 44 {
		t.Fatalf("expected 44 Outline collections, got %d", got)
	}

	team := save(t, app, "teams", map[string]any{"name": "Acme"})
	if len(team.Id) != 36 {
		t.Fatalf("expected a uuid id, got %q", team.Id)
	}
	user := save(t, app, "users", map[string]any{
		"name": "Ada", "email": "ada@example.com", "teamId": team.Id,
	})
	coll := save(t, app, "collections", map[string]any{
		"name": "Engineering", "teamId": team.Id, "createdById": user.Id,
	})
	doc := save(t, app, "documents", map[string]any{
		"title": "Hello", "teamId": team.Id, "outlineCollectionId": coll.Id,
		"createdById": user.Id, "lastModifiedById": user.Id,
		"content": map[string]any{"type": "doc"},
	})
	if doc.GetDateTime("createdAt").IsZero() {
		t.Fatal("expected createdAt to be set")
	}

	// A document subscription and a collection subscription for the same
	// user and event must not collide on their empty columns.
	save(t, app, "subscriptions", map[string]any{
		"userId": user.Id, "documentId": doc.Id, "event": "documents.update",
	})
	save(t, app, "subscriptions", map[string]any{
		"userId": user.Id, "outlineCollectionId": coll.Id, "event": "documents.update",
	})

	// Deleting a team cascades like the Postgres foreign keys do.
	if err := app.Delete(team); err != nil {
		t.Fatal(err)
	}
	if _, err := app.FindRecordById("documents", doc.Id); err == nil {
		t.Fatal("expected the document to be deleted with its team")
	}
}
