package records_test

import (
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	_ "github.com/milesibastos/outline/pocketbase/migrations"
	"github.com/milesibastos/outline/pocketbase/records"
)

func TestNewAppliesOutlineDefaults(t *testing.T) {
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	teams, err := app.FindCollectionByNameOrId("teams")
	if err != nil {
		t.Fatal(err)
	}
	team := records.New(teams)
	team.Set("name", "Acme")
	if err := app.Save(team); err != nil {
		t.Fatal(err)
	}
	team, err = app.FindRecordById("teams", team.Id)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sharing", "documentEmbeds", "memberCollectionCreate", "memberTeamCreate"} {
		if !team.GetBool(name) {
			t.Fatalf("expected teams.%s to default to true", name)
		}
	}
	if got := team.GetString("defaultUserRole"); got != "member" {
		t.Fatalf("expected teams.defaultUserRole to default to member, got %q", got)
	}

	views, err := app.FindCollectionByNameOrId("views")
	if err != nil {
		t.Fatal(err)
	}
	if got := records.New(views).GetInt("count"); got != 1 {
		t.Fatalf("expected views.count to default to 1, got %d", got)
	}

	relationships, err := app.FindCollectionByNameOrId("relationships")
	if err != nil {
		t.Fatal(err)
	}
	if got := records.New(relationships).GetString("type"); got != "backlink" {
		t.Fatalf("expected relationships.type to default to backlink, got %q", got)
	}

	// Explicit values still win over defaults.
	team = records.New(teams)
	team.Set("sharing", false)
	if team.GetBool("sharing") {
		t.Fatal("expected an explicit false to override the default")
	}
}

// Sequelize gives a new row one timestamp for createdAt and updatedAt, so a
// record never updated reads as created. PocketBase reads the clock once per
// autodate field.
func TestRegisterGivesNewRecordsOneTimestamp(t *testing.T) {
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	records.Register(app)
	teams, err := app.FindCollectionByNameOrId("teams")
	if err != nil {
		t.Fatal(err)
	}

	// The autodate fields read the clock with nanoseconds, so without the
	// hook the two values differ on every save.
	r := records.New(teams)
	r.Set("name", "Acme")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	if created, updated := r.GetDateTime("createdAt"), r.GetDateTime("updatedAt"); created.IsZero() || !created.Equal(updated) {
		t.Fatalf("createdAt %v, updatedAt %v", created, updated)
	}

	// The stored values, which links.lastActivity compares, are one too.
	stored, err := app.FindRecordById("teams", r.Id)
	if err != nil {
		t.Fatal(err)
	}
	if created, updated := stored.GetString("createdAt"), stored.GetString("updatedAt"); created == "" || created != updated {
		t.Fatalf("stored createdAt %q, updatedAt %q", created, updated)
	}

	// A createdAt set by hand, as imports do, is kept.
	r = records.New(teams)
	r.Set("name", "Imported")
	past, err := types.ParseDateTime("2020-01-01 00:00:00.000Z")
	if err != nil {
		t.Fatal(err)
	}
	r.SetRaw("createdAt", past)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	if !r.GetDateTime("createdAt").Equal(past) || r.GetDateTime("updatedAt").Equal(past) {
		t.Fatalf("createdAt %v, updatedAt %v", r.GetDateTime("createdAt"), r.GetDateTime("updatedAt"))
	}

	// An update still moves updatedAt alone.
	r.Set("name", "Renamed")
	before := r.GetDateTime("updatedAt")
	time.Sleep(2 * time.Millisecond)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	if !r.GetDateTime("createdAt").Equal(past) || !r.GetDateTime("updatedAt").After(before) {
		t.Fatalf("createdAt %v, updatedAt %v after an update", r.GetDateTime("createdAt"), r.GetDateTime("updatedAt"))
	}

	// An insert that fails leaves no timestamp behind, so a resave reads the
	// clock again instead of keeping the failed attempt's time.
	taken := records.New(teams)
	taken.Load(map[string]any{"name": "Taken", "subdomain": "taken"})
	if err := app.Save(taken); err != nil {
		t.Fatal(err)
	}
	r = records.New(teams)
	r.Load(map[string]any{"name": "Duplicate", "subdomain": "taken"})
	if err := app.Save(r); err == nil {
		t.Fatal("expected a duplicate subdomain to fail the insert")
	}
	if !r.GetDateTime("createdAt").IsZero() || !r.GetDateTime("updatedAt").IsZero() {
		t.Fatalf("createdAt %v, updatedAt %v after a failed insert", r.GetDateTime("createdAt"), r.GetDateTime("updatedAt"))
	}
	r.Set("subdomain", "free")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	if created, updated := r.GetDateTime("createdAt"), r.GetDateTime("updatedAt"); created.IsZero() || !created.Equal(updated) {
		t.Fatalf("createdAt %v, updatedAt %v after a resave", created, updated)
	}
}
