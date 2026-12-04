package present

import (
	"encoding/json"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// A user saved with null notification settings is presented with {}, as
// Outline's column is NOT NULL DEFAULT '{}', while null preferences stay
// null.
func TestUserWithNullNotificationSettings(t *testing.T) {
	c := core.NewBaseCollection("users")
	c.Fields.Add(
		&core.JSONField{Name: "notificationSettings"},
		&core.JSONField{Name: "preferences"},
	)
	u := core.NewRecord(c)
	out := UserWith(u, UserOptions{IncludeDetails: true})
	got, err := json.Marshal(out["notificationSettings"])
	if err != nil || string(got) != "{}" {
		t.Fatalf("notificationSettings = %s, %v", got, err)
	}
	if out["preferences"] != nil {
		t.Fatalf("preferences = %v, want nil", out["preferences"])
	}
}
