package records_test

import (
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/pocketbase/pocketbase/tools/types"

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

	// A createdAt set by hand, as imports do, is kept.
	r = records.New(teams)
	r.Set("name", "Imported")
	past, _ := types.ParseDateTime("2020-01-01 00:00:00.000Z")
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
}
