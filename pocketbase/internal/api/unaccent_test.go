package api_test

import (
	"testing"

	"github.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestUnaccent(t *testing.T) {
	for in, want := range map[string]string{
		"Brët Victor": "bret victor", "Ken Thompsoń": "ken thompson", "JÁMIE": "jamie",
		"Straße": "strasse", "Łódź": "lodz", "Søren": "soren", "Отчёт": "отчет", "plain": "plain",
	} {
		if got := api.Unaccent(in); got != want {
			t.Errorf("Unaccent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnaccentContains(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	for _, name := range []string{"Brët Victor", "Ken Thompsoń", "Jámie Zawinsky", "Alan Kay", "50% off_"} {
		testutil.User(t, app, team, name, "member")
	}
	for query, want := range map[string]int{"e": 3, "BRET": 1, "thompsón": 1, "%": 1, "_": 1, "zzz": 0} {
		if got := testutil.Count(t, app, "users", api.UnaccentContains("name", query)); got != want {
			t.Errorf("query %q matched %d users, want %d", query, got, want)
		}
	}
	if got := testutil.Count(t, app, "users", dbx.And(api.UnaccentContains("name", "e"), api.UnaccentContains("email", "ken"))); got != 1 {
		t.Errorf("expected combined conditions to bind their own parameters, got %d", got)
	}
}
