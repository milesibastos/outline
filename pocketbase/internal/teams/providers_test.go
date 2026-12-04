package teams_test

import (
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ported from server/routes/api/authenticationProviders/authenticationProviders.test.ts.

func TestAuthenticationProvidersInfo(t *testing.T) {
	f := setup(t, false)

	// should return auth provider
	res := f.as(t, f.admin).Post("/api/authenticationProviders.info", map[string]any{"id": f.slack.Id}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["name"] != "slack" || data["isEnabled"] != true || data["isConnected"] != true {
		t.Fatalf("unexpected provider %v", data)
	}
	if p := abilities(t, res); p["read"] != true || p["update"] != true {
		t.Fatalf("unexpected policy %v", p)
	}

	// should require authorization: an admin, of the provider's workspace
	f.as(t, f.member).Post("/api/authenticationProviders.info", map[string]any{"id": f.slack.Id}).Expect(t, http.StatusForbidden)
	other := testutil.Team(t, f.app, "Other")
	f.as(t, testutil.User(t, f.app, other, "admin@other.test", "admin")).
		Post("/api/authenticationProviders.info", map[string]any{"id": f.slack.Id}).Expect(t, http.StatusForbidden)

	// should require authentication
	if rec := f.anonymous("/api/authenticationProviders.info", map[string]any{"id": f.slack.Id}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAuthenticationProvidersUpdate(t *testing.T) {
	f := setup(t, false)
	admin := f.as(t, f.admin)
	google := f.provider(t, f.team, "google")

	// requires the group sync entitlement to enable group sync
	admin.Post("/api/authenticationProviders.update", map[string]any{"id": google.Id, "settings": map[string]any{"groupSyncEnabled": true}}).
		Expect(t, http.StatusForbidden)
	if f.find(t, "authentication_providers", google.Id).GetString("settings") != "null" && f.find(t, "authentication_providers", google.Id).GetString("settings") != "" {
		t.Fatal("settings must not change")
	}

	// allows disabling group sync without the group sync entitlement
	google.Set("settings", map[string]any{"groupSyncEnabled": true, "groupClaim": "groups"})
	if err := f.app.Save(google); err != nil {
		t.Fatal(err)
	}
	res := admin.Post("/api/authenticationProviders.update", map[string]any{"id": google.Id, "settings": map[string]any{"groupSyncEnabled": false}}).
		Expect(t, http.StatusOK)
	if s := res.Data()["settings"].(map[string]any); s["groupSyncEnabled"] != false || s["groupClaim"] != "groups" {
		t.Fatalf("expected merged settings, got %v", s)
	}

	// An empty list of scopes clears them.
	admin.Post("/api/authenticationProviders.update", map[string]any{"id": google.Id, "settings": map[string]any{"groupSyncScopes": []string{"groups"}}}).
		Expect(t, http.StatusOK)
	res = admin.Post("/api/authenticationProviders.update", map[string]any{"id": google.Id, "settings": map[string]any{"groupSyncScopes": []string{}}}).
		Expect(t, http.StatusOK)
	if scopes, ok := res.Data()["settings"].(map[string]any)["groupSyncScopes"].([]any); !ok || len(scopes) != 0 {
		t.Fatalf("expected the scopes to be cleared, got %v", res.Data()["settings"])
	}

	// null is not a value of isEnabled or settings.
	admin.Post("/api/authenticationProviders.update", map[string]any{"id": google.Id, "isEnabled": nil}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/authenticationProviders.update", map[string]any{"id": google.Id, "settings": nil}).Expect(t, http.StatusBadRequest)

	// should allow admins to disable
	data := admin.Post("/api/authenticationProviders.update", map[string]any{"id": google.Id, "isEnabled": false}).Expect(t, http.StatusOK).Data()
	if data["name"] != "google" || data["isEnabled"] != false || data["isConnected"] != true {
		t.Fatalf("unexpected provider %v", data)
	}
	if f.count(t, "events", dbx.HashExp{"name": "authentication_providers.update", "modelId": google.Id}) != 4 {
		t.Fatal("expected authentication_providers.update events")
	}

	// should not allow admins to disable the last provider without email
	// sign-in
	admin.Post("/api/authenticationProviders.update", map[string]any{"id": f.slack.Id, "isEnabled": false}).Expect(t, http.StatusBadRequest)
	f.enableEmail(t)
	admin.Post("/api/authenticationProviders.update", map[string]any{"id": f.slack.Id, "isEnabled": false}).Expect(t, http.StatusOK)
	admin.Post("/api/authenticationProviders.update", map[string]any{"id": f.slack.Id, "isEnabled": true}).Expect(t, http.StatusOK)

	// should require authorization, an app session and authentication
	f.as(t, f.member).Post("/api/authenticationProviders.update", map[string]any{"id": f.slack.Id, "isEnabled": false}).Expect(t, http.StatusForbidden)
	if rec := f.anonymous("/api/authenticationProviders.update", map[string]any{"id": f.slack.Id, "isEnabled": false}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	admin.Post("/api/authenticationProviders.update", map[string]any{"id": f.slack.Id, "settings": map[string]any{"groupClaim": 3}}).Expect(t, http.StatusBadRequest)
}

func TestAuthenticationProvidersStartGroupSync(t *testing.T) {
	f := setup(t, false)
	// requires the group sync entitlement
	f.as(t, f.admin).Post("/api/authenticationProviders.startGroupSync", map[string]any{"id": f.slack.Id}).Expect(t, http.StatusForbidden)
}

func TestAuthenticationProvidersList(t *testing.T) {
	f := setup(t, false)
	err := auth.ConfigureProviders(f.app, []core.OAuth2ProviderConfig{
		{Name: "slack", ClientId: "id", ClientSecret: "secret"},
		{Name: "google", ClientId: "id", ClientSecret: "secret"},
		{Name: "oidc", ClientId: "id", ClientSecret: "secret", DisplayName: "Acme SSO"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A disabled provider is listed after the enabled ones.
	google := f.provider(t, f.team, "google")
	google.Set("enabled", false)
	if err := f.app.Save(google); err != nil {
		t.Fatal(err)
	}

	// should return enabled and available auth providers
	list := f.as(t, f.admin).Post("/api/authenticationProviders.list", nil).Expect(t, http.StatusOK).List()
	if len(list) != 3 {
		t.Fatalf("expected 3 providers, got %v", list)
	}
	want := []struct {
		name, display      string
		enabled, connected bool
	}{{"slack", "Slack", true, true}, {"google", "Google", false, true}, {"oidc", "Acme SSO", false, false}}
	for i, w := range want {
		p := list[i]
		if p["name"] != w.name || p["displayName"] != w.display || p["isEnabled"] != w.enabled || p["isConnected"] != w.connected || p["groupSyncSupported"] != false {
			t.Fatalf("provider %d: unexpected %v", i, p)
		}
	}
	if list[0]["id"] != f.slack.Id || list[2]["id"] != "oidc" {
		t.Fatalf("connected providers carry their id: %v", list)
	}

	// should require authentication, and an admin
	if rec := f.anonymous("/api/authenticationProviders.list", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	f.as(t, f.member).Post("/api/authenticationProviders.list", nil).Expect(t, http.StatusForbidden)
}

func TestAuthenticationProvidersDelete(t *testing.T) {
	// should disable the provider on self-hosted and keep the row
	f := setup(t, false)
	google := f.provider(t, f.team, "google")
	f.as(t, f.member).Post("/api/authenticationProviders.delete", map[string]any{"id": google.Id}).Expect(t, http.StatusForbidden)
	if rec := f.anonymous("/api/authenticationProviders.delete", map[string]any{"id": google.Id}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	f.as(t, f.admin).Post("/api/authenticationProviders.delete", map[string]any{"id": google.Id}).Expect(t, http.StatusOK)
	if f.find(t, "authentication_providers", google.Id).GetBool("enabled") {
		t.Fatal("expected the provider to be disabled")
	}
	// The last enabled provider stays.
	f.as(t, f.admin).Post("/api/authenticationProviders.delete", map[string]any{"id": f.slack.Id}).Expect(t, http.StatusBadRequest)

	// should destroy the provider on cloud hosted
	f = setup(t, true)
	google = f.provider(t, f.team, "google")
	f.as(t, f.admin).Post("/api/authenticationProviders.delete", map[string]any{"id": google.Id}).Expect(t, http.StatusOK)
	if f.count(t, "authentication_providers", dbx.HashExp{"id": google.Id}) != 0 {
		t.Fatal("expected the provider to be deleted")
	}
}
