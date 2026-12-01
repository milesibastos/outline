package migrations_test

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"

	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func newApp(t *testing.T) core.App {
	t.Helper()
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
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

	// The audit log keeps who acted after the user is deleted.
	actor := save(t, app, "users", map[string]any{
		"name": "Grace", "email": "grace@example.com", "teamId": team.Id,
	})
	event := save(t, app, "events", map[string]any{
		"name": "documents.update", "actorId": actor.Id, "teamId": team.Id,
		"documentId": doc.Id,
	})
	if err := app.Delete(actor); err != nil {
		t.Fatal(err)
	}
	event, err = app.FindRecordById("events", event.Id)
	if err != nil {
		t.Fatal(err)
	}
	if event.GetString("actorId") != actor.Id {
		t.Fatalf("expected the event to keep its actor, got %q", event.GetString("actorId"))
	}

	// Deleting a team cascades like the Postgres foreign keys do.
	if err := app.Delete(team); err != nil {
		t.Fatal(err)
	}
	if _, err := app.FindRecordById("documents", doc.Id); err == nil {
		t.Fatal("expected the document to be deleted with its team")
	}
}
