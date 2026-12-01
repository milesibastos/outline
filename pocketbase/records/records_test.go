package records_test

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"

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
