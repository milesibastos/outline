package present

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// IntegrationPlugin is a plugin's Hook.IntegrationSettings registration
// (plugins/*/server/index.ts): the settings keys it stores on its
// service's integrations, which presentSettings exposes, and the schema
// integrations.create and update accept for them.
type IntegrationPlugin struct {
	Service string
	Keys    []string
	// VisibleToGuests exposes the keys to guests too.
	VisibleToGuests bool
	// Shape validates settings sent for the plugin, keeping only the keys
	// it names, like a zod object. nil when the plugin has no schema.
	Shape func(in map[string]any) (map[string]any, bool)
}

// IntegrationPlugins are the registrations, in the order plugins load, which
// is the order the request schema's union tries their shapes. The
// integrations package fills in the shapes.
var IntegrationPlugins = []*IntegrationPlugin{
	{Service: "diagrams", Keys: []string{"diagrams"}, VisibleToGuests: true},
	{Service: "figma", Keys: []string{"figma"}},
	{Service: "gitea", Keys: []string{"gitea"}},
	{Service: "github", Keys: []string{"github"}},
	{Service: "gitlab", Keys: []string{"gitlab"}},
	{Service: "linear", Keys: []string{"linear"}},
}

// Integration is server/presenters/integration.ts. viewer is the user the
// integration is presented to, or nil (webhook payloads), which sees no
// linked account settings.
func Integration(i *core.Record, viewer *core.Record) map[string]any {
	return map[string]any{
		"id":               i.Id,
		"type":             i.GetString("type"),
		"userId":           Nullable(i.GetString("userId")),
		"collectionId":     Nullable(i.GetString("outlineCollectionId")),
		"authenticationId": Nullable(i.GetString("authenticationId")),
		"service":          i.GetString("service"),
		"events":           JSON(i, "events"),
		"settings":         integrationSettings(i, viewer),
		"createdAt":        Time(i.GetDateTime("createdAt")),
		"updatedAt":        Time(i.GetDateTime("updatedAt")),
	}
}

// integrationSettings is Integration.presentSettings: each type exposes only
// the fields its client reads, so secrets such as a Slack webhook url never
// leave the server. nil leaves the key out, as undefined does in Node.
func integrationSettings(i *core.Record, viewer *core.Record) any {
	var settings map[string]any
	_ = i.UnmarshalJSONField("settings", &settings)
	pick := func(keys ...string) map[string]any {
		out := map[string]any{}
		for _, k := range keys {
			if v, ok := settings[k]; ok {
				out[k] = v
			}
		}
		return out
	}
	// presentPluginSettings: the keys plugins registered for the service.
	plugin := func(guest bool) map[string]any {
		var keys []string
		for _, p := range IntegrationPlugins {
			if p.Service == i.GetString("service") && (!guest || p.VisibleToGuests) {
				keys = append(keys, p.Keys...)
			}
		}
		return pick(keys...)
	}
	switch i.GetString("type") {
	case policy.IntegrationTypeEmbed:
		out := plugin(viewer != nil && viewer.GetString("role") == policy.RoleGuest)
		if v, ok := settings["url"]; ok {
			out["url"] = v
		}
		return out
	case policy.IntegrationTypeAnalytics:
		return pick("measurementId", "instanceUrl", "scriptName")
	case policy.IntegrationTypePost:
		return pick("channel")
	case policy.IntegrationTypeLinkedAccount:
		// Linked accounts hold personal details, only the owner sees them.
		if viewer == nil || viewer.Id != i.GetString("userId") {
			return nil
		}
		return plugin(false)
	}
	return nil
}
