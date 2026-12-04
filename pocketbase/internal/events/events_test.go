package events_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports the changeset cases of server/models/base/Model.test.ts: the
// changes an update event carries. The rest of that file tests Sequelize
// helpers: fill and updateWithCtx are api.Body's unset keys,
// findOrCreateWithCtx is a unique index, and findAllInBatches is the batches
// of internal/cleanup (TestDestroyTeam).
func TestChangeset(t *testing.T) {
	app := testutil.App(t)
	pub := &testutil.Events{}
	events.Register(app, pub, "teams", "documents")
	team := testutil.Team(t, app, "Test Team")
	user := testutil.User(t, app, team, "user@example.com", "admin")
	ctx := reqctx.WithEvent(reqctx.WithActor(context.Background(), reqctx.Actor{UserID: user.Id, TeamID: team.Id}), reqctx.EventOptions{})

	// save saves rec, read again, with fields set and returns its event.
	save := func(t *testing.T, rec *core.Record, fields map[string]any) events.Event {
		t.Helper()
		rec, err := app.FindRecordById(rec.Collection(), rec.Id)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range fields {
			rec.Set(k, v)
		}
		before := len(pub.All())
		if err := app.WithContext(ctx).Save(rec); err != nil {
			t.Fatal(err)
		}
		all := pub.All()
		if len(all) == before {
			t.Fatal("the update published no event")
		}
		e := all[len(all)-1]
		if e.ModelID != rec.Id || !strings.HasSuffix(e.Name, ".update") {
			t.Fatalf("last event is %s of %s, not the update of %s", e.Name, e.ModelID, rec.Id)
		}
		return e
	}

	// update saves rec like save and returns its event's changes, as JSON.
	update := func(t *testing.T, rec *core.Record, fields map[string]any) (attributes, previous string) {
		t.Helper()
		e := save(t, rec, fields)
		if e.Changes == nil {
			t.Fatalf("event %s has no changes", e.Name)
		}
		a, _ := json.Marshal(e.Changes.Attributes)
		p, _ := json.Marshal(e.Changes.Previous)
		return string(a), string(p)
	}
	expect := func(t *testing.T, gotA, gotP, wantA, wantP string) {
		t.Helper()
		if gotA != wantA || gotP != wantP {
			t.Fatalf("attributes %s, previous %s; want %s, %s", gotA, gotP, wantA, wantP)
		}
	}

	t.Run("should return attributes changed since last save", func(t *testing.T) {
		a, p := update(t, team, map[string]any{"name": "New Name"})
		expect(t, a, p, `{"name":"New Name"}`, `{"name":"Test Team"}`)

		// Once saved, the record has no changes left.
		if e := save(t, team, nil); e.Changes != nil {
			a, _ := json.Marshal(e.Changes)
			t.Fatalf("changes %s, want none", a)
		}
	})
	t.Run("should return partial of objects", func(t *testing.T) {
		// Outline's preferences start as {}; a null value is not an object.
		testutil.Set(t, app, team, "preferences", map[string]any{})
		a, p := update(t, team, map[string]any{"preferences": map[string]any{"commenting": "none"}})
		expect(t, a, p, `{"preferences":{"commenting":"none"}}`, `{"preferences":{}}`)

		// Only the keys that changed, both ways.
		a, p = update(t, team, map[string]any{"preferences": map[string]any{"commenting": "none", "documentEmbeds": false}})
		expect(t, a, p, `{"preferences":{"documentEmbeds":false}}`, `{"preferences":{}}`)
		a, p = update(t, team, map[string]any{"preferences": map[string]any{"commenting": "all"}})
		expect(t, a, p, `{"preferences":{"commenting":"all"}}`, `{"preferences":{"commenting":"none","documentEmbeds":false}}`)

		// An equal object stored with another key order, as Postgres jsonb
		// prints it, is not a change.
		testutil.Set(t, app, team, "preferences", types.JSONRaw(`{"mcp": false, "commenting": "all"}`))
		if e := save(t, team, map[string]any{"preferences": map[string]any{"commenting": "all", "mcp": false}}); e.Changes != nil {
			a, _ := json.Marshal(e.Changes)
			t.Fatalf("changes %s, want none", a)
		}
	})
	t.Run("should return boolean values", func(t *testing.T) {
		a, p := update(t, team, map[string]any{"guestSignin": true})
		expect(t, a, p, `{"guestSignin":true}`, `{"guestSignin":false}`)
	})
	t.Run("should return full array if value changed", func(t *testing.T) {
		doc := testutil.Document(t, app, nil, user, "Doc", map[string]any{"collaboratorIds": []string{user.Id}})
		a, p := update(t, doc, map[string]any{"collaboratorIds": []string{user.Id, "other"}})
		expect(t, a, p, `{"collaboratorIds":["`+user.Id+`","other"]}`, `{"collaboratorIds":["`+user.Id+`"]}`)
	})
}
