package integrations_test

import (
	"net/http"
	"reflect"
	"testing"
)

// The tests of plugins/diagrams/server/diagrams.test.ts: the plugin's
// Hook.IntegrationSettings registration (pluginSchemas and
// present.IntegrationPlugins) on the integrations API.

// diagramsSettings returns new settings of a diagrams integration on each
// call, so a test that changes them cannot change what another expects.
func diagramsSettings() map[string]any {
	return map[string]any{"diagrams": map[string]any{"url": "https://diagrams.example.com/"}}
}

func TestCreateAcceptsDiagramsSettings(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.admin).Post("/api/integrations.create", map[string]any{
		"type": "embed", "service": "diagrams", "settings": diagramsSettings(),
	}).Expect(t, http.StatusOK)
	if s := res.Data()["settings"]; !reflect.DeepEqual(s, diagramsSettings()) {
		t.Fatalf("settings = %v", s)
	}
}

func TestCreateRejectsInvalidDiagramsSettings(t *testing.T) {
	f := setup(t)
	f.as(t, f.admin).Post("/api/integrations.create", map[string]any{
		"type": "embed", "service": "diagrams",
		"settings": map[string]any{"diagrams": map[string]any{"url": "not a url"}},
	}).ExpectError(t, http.StatusBadRequest, "url: Invalid URL")
}

func TestListExposesDiagramsSettingsToGuests(t *testing.T) {
	f := setup(t)
	f.integration(t, map[string]any{"service": "diagrams", "type": "embed", "settings": diagramsSettings()})
	items := f.as(t, f.guest).Post("/api/integrations.list", nil).Expect(t, http.StatusOK).List()
	if len(items) != 1 || !reflect.DeepEqual(items[0]["settings"], diagramsSettings()) {
		t.Fatalf("items = %v", items)
	}
}
