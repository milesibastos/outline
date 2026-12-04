package api_test

import (
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestUnaccent(t *testing.T) {
	for in, want := range map[string]string{
		"Brët Victor": "bret victor", "Ken Thompsoń": "ken thompson", "JÁMIE": "jamie",
		"Straße": "strasse", "Łódź": "lodz", "Søren": "soren", "Отчёт": "отчет", "plain": "plain",
		"Việt": "viet", "Άρης": "αρης", "ΣΊΣΥΦΟΣ": "σισυφοσ", "İzmir": "izmir", "e\u0301": "e",
		"O’Brien": "o'brien", "ﬁle": "file", "\u212Aelvin": "kelvin", "¼": "1/4", "ʀ": "R",

		// Postgres has no rule for ǿ, whose base letter ø is not a plain
		// letter, and keeps the letters and marks of other scripts.
		"Ǿrsted": "ǿrsted", "Йоган": "йоган", "กิน": "กิน", "ガ": "ガ", "क्षमा": "क्षमा",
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
	for query, want := range map[string]int{
		"e": 3, "BRET": 1, "thompsón": 1, "%": 1, "_": 1, "zzz": 0,

		// Longer than SQLite's limit on LIKE patterns.
		strings.Repeat("a", 60000): 0,
	} {
		if got := testutil.Count(t, app, "users", api.UnaccentContains("name", query)); got != want {
			t.Errorf("query %.20q matched %d users, want %d", query, got, want)
		}
	}

	// Only Jámie Zawinsky has both. Were the two texts bound under one
	// name, both columns would be compared with the same text, and 3 or 2
	// users would match.
	if got := testutil.Count(t, app, "users", dbx.And(api.UnaccentContains("name", "e"), api.UnaccentContains("email", "a"))); got != 1 {
		t.Errorf("expected combined conditions to bind their own parameters, got %d", got)
	}
}
