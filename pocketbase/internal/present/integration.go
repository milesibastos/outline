package present

import (
	"github.com/pocketbase/pocketbase/core"
)

// IntegrationSettingKeys are the settings keys that plugins register for
// their service with Hook.IntegrationSettings (plugins/*/server/index.ts),
// which presentSettings exposes on embed and linked account integrations.
var IntegrationSettingKeys = map[string]PluginSettings{
	"diagrams": {Keys: []string{"diagrams"}, VisibleToGuests: true},
	"figma":    {Keys: []string{"figma"}},
	"gitea":    {Keys: []string{"gitea"}},
	"github":   {Keys: []string{"github"}},
	"gitlab":   {Keys: []string{"gitlab"}},
	"linear":   {Keys: []string{"linear"}},
}

// PluginSettings are the settings keys a plugin registers for its service.
type PluginSettings struct {
	Keys []string
	// VisibleToGuests exposes the keys to guests too.
	VisibleToGuests bool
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
	plugin := func(guest bool) map[string]any {
		var keys []string
		if p, ok := IntegrationSettingKeys[i.GetString("service")]; ok && (!guest || p.VisibleToGuests) {
			keys = p.Keys
		}
		return pick(keys...)
	}
	switch i.GetString("type") {
	case "embed":
		out := plugin(viewer != nil && viewer.GetString("role") == "guest")
		if v, ok := settings["url"]; ok {
			out["url"] = v
		}
		return out
	case "analytics":
		return pick("measurementId", "instanceUrl", "scriptName")
	case "post":
		return pick("channel")
	case "linkedAccount":
		// Linked accounts hold personal details, only the owner sees them.
		if viewer == nil || viewer.Id != i.GetString("userId") {
			return nil
		}
		return plugin(false)
	}
	return nil
}
