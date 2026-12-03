package migrations_test

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"
)

func TestTeamSetPreferencesBackfill(t *testing.T) {
	app := newApp(t)
	created := "2024-01-01 00:00:00.000Z"
	signIn := save(t, app, "teams", map[string]any{"name": "First sign-in"})
	withPrefs := save(t, app, "teams", map[string]any{"name": "Other prefs", "preferences": map[string]any{"emailDisplay": "none"}})
	imported := save(t, app, "teams", map[string]any{
		"name": "Imported", "lastActiveAt": created,
		"preferences": map[string]any{"membersCanInvite": false},
	})
	optedOut := save(t, app, "teams", map[string]any{"name": "Opted out", "preferences": map[string]any{"membersCanInvite": false}})

	var up func(core.App) error
	for _, mig := range core.AppMigrations.Items() {
		if mig.File == "1764820000_team_setpreferences_backfill.go" {
			up = mig.Up
		}
	}
	if up == nil {
		t.Fatal("migration not registered")
	}
	if err := up(app); err != nil {
		t.Fatal(err)
	}

	reload := func(r *core.Record) (map[string]any, *core.Record) {
		t.Helper()
		fresh, err := app.FindRecordById("teams", r.Id)
		if err != nil {
			t.Fatal(err)
		}
		prefs := map[string]any{}
		_ = fresh.UnmarshalJSONField("preferences", &prefs)
		return prefs, fresh
	}

	for _, r := range []*core.Record{signIn, withPrefs} {
		prefs, fresh := reload(r)
		if prefs["membersCanInvite"] != true || !fresh.GetDateTime("lastActiveAt").Equal(fresh.GetDateTime("createdAt")) {
			t.Errorf("%s: preferences %v, lastActiveAt %v", r.GetString("name"), prefs, fresh.GetDateTime("lastActiveAt"))
		}
	}
	if prefs, _ := reload(withPrefs); prefs["emailDisplay"] != "none" {
		t.Errorf("other preferences lost: %v", prefs)
	}

	// Teams that have the key or a lastActiveAt keep their values.
	for _, r := range []*core.Record{imported, optedOut} {
		if prefs, fresh := reload(r); prefs["membersCanInvite"] != false ||
			fresh.GetString("lastActiveAt") != r.GetString("lastActiveAt") {
			t.Errorf("%s changed: preferences %v, lastActiveAt %v", r.GetString("name"), prefs, fresh.GetDateTime("lastActiveAt"))
		}
	}
}
