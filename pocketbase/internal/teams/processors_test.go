package teams_test

import (
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/teams"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// ApiKeyCleanupProcessor has no test in Outline.
func TestApiKeyCleanupProcessor(t *testing.T) {
	type keys struct{ admin, member, viewer, outsider *core.Record }
	setup := func(t *testing.T) (core.App, *core.Record, keys) {
		app := testutil.App(t)
		team := testutil.Team(t, app, "Acme")
		other := testutil.Team(t, app, "Other")
		key := func(user *core.Record) *core.Record {
			return testutil.Save(t, app, "apiKeys", map[string]any{"name": "Key", "userId": user.Id, "hash": user.Id})
		}
		return app, team, keys{
			admin:    key(testutil.User(t, app, team, "admin@example.com", "admin")),
			member:   key(testutil.User(t, app, team, "member@example.com", "member")),
			viewer:   key(testutil.User(t, app, team, "viewer@example.com", "viewer")),
			outsider: key(testutil.User(t, app, other, "outsider@example.com", "member")),
		}
	}
	// update publishes teams.update with membersCanCreateApiKey changing
	// from !allowed to allowed, and waits for the processor.
	update := func(t *testing.T, app core.App, team *core.Record, allowed bool) {
		q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond})
		teams.RegisterProcessors(q)
		if err := q.Start(); err != nil {
			t.Fatal(err)
		}
		defer q.Stop()
		err := q.Publish(app, events.Event{Name: "teams.update", TeamID: team.Id, ModelID: team.Id, Changes: &events.Changes{
			Attributes: map[string]any{"preferences": map[string]any{"membersCanCreateApiKey": allowed}},
			Previous:   map[string]any{"preferences": map[string]any{"membersCanCreateApiKey": !allowed}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if testutil.Count(t, app, jobs.Collection) == 0 {
				return
			}
		}
		t.Fatal("the processor did not finish")
	}
	deleted := func(t *testing.T, app core.App, key *core.Record) bool {
		fresh, err := app.FindRecordById("apiKeys", key.Id)
		if err != nil {
			t.Fatal(err)
		}
		return !fresh.GetDateTime("deletedAt").IsZero()
	}

	t.Run("deletes the keys of non-admins when members may no longer create them", func(t *testing.T) {
		app, team, k := setup(t)
		update(t, app, team, false)
		if !deleted(t, app, k.member) || !deleted(t, app, k.viewer) {
			t.Error("kept a key of a non-admin")
		}
		if deleted(t, app, k.admin) || deleted(t, app, k.outsider) {
			t.Error("deleted a key of an admin or of another team")
		}
	})

	t.Run("keeps keys when members may create them", func(t *testing.T) {
		app, team, k := setup(t)
		update(t, app, team, true)
		for _, key := range []*core.Record{k.admin, k.member, k.viewer, k.outsider} {
			if deleted(t, app, key) {
				t.Error("deleted a key")
			}
		}
	})

	t.Run("keeps the deletion time of keys already deleted", func(t *testing.T) {
		app, team, k := setup(t)
		at, _ := types.ParseDateTime("2020-01-01 00:00:00.000Z")
		testutil.Set(t, app, k.member, "deletedAt", at)
		update(t, app, team, false)
		fresh, err := app.FindRecordById("apiKeys", k.member.Id)
		if err != nil {
			t.Fatal(err)
		}
		if !fresh.GetDateTime("deletedAt").Equal(at) {
			t.Errorf("deletedAt %s", fresh.GetDateTime("deletedAt"))
		}
	})
}
