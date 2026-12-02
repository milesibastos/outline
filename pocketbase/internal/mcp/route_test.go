package mcp

import (
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// TestMarkMCPUserKeepsLaterChanges checks that setting the flag on the user
// loaded for a request does not write back the rest of that copy, such as a
// role an admin changed while the request was served.
func TestMarkMCPUserKeepsLaterChanges(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "user@acme.test", "member")
	user.Set("flags", map[string]int{"inviteSent": 2})
	if err := app.Save(user); err != nil {
		t.Fatal(err)
	}

	stale, err := app.FindRecordById("users", user.Id)
	if err != nil {
		t.Fatal(err)
	}
	user.Set("role", "viewer")
	if err := app.Save(user); err != nil {
		t.Fatal(err)
	}

	if err := markMCPUser(app, stale); err != nil {
		t.Fatal(err)
	}
	fresh, err := app.FindRecordById("users", user.Id)
	if err != nil {
		t.Fatal(err)
	}
	var flags map[string]int
	_ = fresh.UnmarshalJSONField("flags", &flags)
	if fresh.GetString("role") != "viewer" || flags["mcp"] != 1 || flags["inviteSent"] != 2 {
		t.Fatalf("role %q, flags %v", fresh.GetString("role"), flags)
	}
}
