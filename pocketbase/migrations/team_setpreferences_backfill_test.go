package migrations_test

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func TestTeamSetPreferencesBackfill(t *testing.T) {
	app := newApp(t)
	revertFrom(t, app, "1764820000_team_setpreferences_backfill.go")

	signIn := save(t, app, "teams", map[string]any{"name": "First sign-in"})
	withPrefs := save(t, app, "teams", map[string]any{"name": "Other prefs", "preferences": map[string]any{"emailDisplay": "none"}})
	imported := save(t, app, "teams", map[string]any{
		"name": "Imported", "lastActiveAt": "2024-01-01 00:00:00.000Z",
		"preferences": map[string]any{"membersCanInvite": false},
	})
	optedOut := save(t, app, "teams", map[string]any{"name": "Opted out", "preferences": map[string]any{"membersCanInvite": false}})

	// Most imported teams never set the key, so Outline's default (false)
	// applies to them.
	importedDefault := save(t, app, "teams", map[string]any{
		"name": "Imported default", "lastActiveAt": "2024-01-01 00:00:00.000Z",
		"preferences": map[string]any{"emailDisplay": "none"},
	})

	if _, err := core.NewMigrationsRunner(app, core.AppMigrations).Up(); err != nil {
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

	// Teams with neither value get both, and keep their other preferences.
	for _, r := range []*core.Record{signIn, withPrefs} {
		prefs, fresh := reload(r)
		if prefs["membersCanInvite"] != true || !fresh.GetDateTime("lastActiveAt").Equal(fresh.GetDateTime("createdAt")) ||
			(r == withPrefs && prefs["emailDisplay"] != "none") {
			t.Errorf("%s: preferences %v, lastActiveAt %v", r.GetString("name"), prefs, fresh.GetDateTime("lastActiveAt"))
		}
	}

	// Teams that have the key or a lastActiveAt keep their values.
	for _, r := range []*core.Record{imported, optedOut} {
		if prefs, fresh := reload(r); prefs["membersCanInvite"] != false ||
			fresh.GetString("lastActiveAt") != r.GetString("lastActiveAt") {
			t.Errorf("%s changed: preferences %v, lastActiveAt %v", r.GetString("name"), prefs, fresh.GetDateTime("lastActiveAt"))
		}
	}

	// An imported team without the key keeps the default.
	prefs, fresh := reload(importedDefault)
	if _, ok := prefs["membersCanInvite"]; ok || prefs["emailDisplay"] != "none" ||
		fresh.GetString("lastActiveAt") != importedDefault.GetString("lastActiveAt") {
		t.Errorf("%s changed: preferences %v, lastActiveAt %v", importedDefault.GetString("name"), prefs, fresh.GetDateTime("lastActiveAt"))
	}
}
