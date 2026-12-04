package present

// Go versions of server/presenters/user.test.ts and its snapshot.

import (
	"encoding/json"
	"reflect"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// buildUser is User.build({id: "123", name: "Test User"}), with the
// model's default role.
func buildUser() *core.Record {
	c := core.NewBaseCollection("users")
	c.Fields.Add(
		&core.TextField{Name: "name"}, &core.TextField{Name: "role"},
		&core.JSONField{Name: "notificationSettings"}, &core.JSONField{Name: "preferences"},
	)
	u := core.NewRecord(c)
	u.Id = "123"
	u.Set("name", "Test User")
	u.Set("role", "member")
	return u
}

func TestNodeUserPresenter(t *testing.T) {
	// The snapshot of both cases: unset dates are null in the JSON, where
	// Node leaves them undefined.
	snapshot := map[string]any{
		"avatarUrl": nil, "color": "#FF5C80", "createdAt": nil, "deletedAt": nil, "id": "123",
		"isSuspended": false, "lastActiveAt": nil, "name": "Test User", "role": "member",
		"timezone": nil, "updatedAt": nil,
	}
	for _, name := range []string{"presents a user", "presents a user without slack data"} {
		t.Run(name, func(t *testing.T) {
			if got := User(buildUser()); !reflect.DeepEqual(got, snapshot) {
				t.Fatalf("got %#v", got)
			}
		})
	}

	t.Run("omits unrecognized preferences and notification settings", func(t *testing.T) {
		u := buildUser()
		u.Set("preferences", `{"seamlessEdit":true,"unknownPreference":true}`)
		u.Set("notificationSettings", `{"documents.publish":true,"unknown.event":true}`)
		data := UserWith(u, UserOptions{IncludeDetails: true})
		if prefs := asMap(data["preferences"]); !reflect.DeepEqual(prefs, map[string]any{"seamlessEdit": true}) {
			t.Fatalf("preferences = %#v", data["preferences"])
		}
		if settings := asMap(data["notificationSettings"]); !reflect.DeepEqual(settings, map[string]any{"documents.publish": true}) {
			t.Fatalf("notificationSettings = %#v", data["notificationSettings"])
		}
	})
}

// asMap is v as JSON decodes an object.
func asMap(v any) map[string]any {
	data, _ := json.Marshal(v)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return out
}
