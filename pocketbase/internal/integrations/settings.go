package integrations

import (
	"net/url"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// readSettings validates the settings of integrations.create and update
// against the union in server/routes/api/integrations/schema.ts. It
// returns nil when the body has none. Like a zod union of plain objects,
// the first shape that parses wins and keys it does not name are dropped:
// {url, channel, channelId} matches {url} first and keeps only the url.
func readSettings(b api.Body) (map[string]any, error) {
	in, ok, err := api.Get[map[string]any](b, "settings")
	if !ok {
		return nil, err
	}
	if in == nil {
		return nil, api.ValidationError("settings: Invalid input")
	}
	for _, shape := range coreShapes {
		if out, ok := shape(in); ok {
			return out, nil
		}
	}
	for _, p := range present.IntegrationPlugins {
		if p.Shape == nil {
			continue
		}
		if out, ok := p.Shape(in); ok {
			return out, nil
		}
	}
	if v, ok := in["url"]; ok && !isURL(v) {
		return nil, api.ValidationError("url: Invalid URL")
	}
	return nil, api.ValidationError("settings: Invalid input")
}

// coreShapes are the union's own shapes, in order: an embed url, analytics,
// a service team id. The plugins' schemas come after them.
var coreShapes = []func(map[string]any) (map[string]any, bool){
	func(in map[string]any) (map[string]any, bool) {
		return map[string]any{"url": in["url"]}, isURL(in["url"])
	},
	func(in map[string]any) (map[string]any, bool) {
		out := map[string]any{"measurementId": in["measurementId"]}
		if !isString(in["measurementId"]) ||
			!optional(in, out, "instanceUrl", isURL) || !optional(in, out, "scriptName", isString) {
			return nil, false
		}
		return out, true
	},
	func(in map[string]any) (map[string]any, bool) {
		return map[string]any{"serviceTeamId": in["serviceTeamId"]}, isString(in["serviceTeamId"])
	},
}

// The plugins' schemas.
func init() {
	for _, p := range present.IntegrationPlugins {
		switch p.Service {
		case "diagrams":
			p.Shape = diagramsShape
		case "gitlab":
			p.Shape = gitlabShape
		}
	}
}

// diagramsShape is plugins/diagrams: { diagrams: { url } }.
func diagramsShape(in map[string]any) (map[string]any, bool) {
	d, ok := in["diagrams"].(map[string]any)
	if !ok || !isURL(d["url"]) {
		return nil, false
	}
	return map[string]any{"diagrams": map[string]any{"url": d["url"]}}, true
}

// gitlabShape is GitLabSettingsSchema: { gitlab: { url?, installation? } }.
func gitlabShape(in map[string]any) (map[string]any, bool) {
	g, ok := in["gitlab"].(map[string]any)
	if !ok {
		return nil, false
	}
	out := map[string]any{}
	if !optional(g, out, "url", isURL) || !optional(g, out, "installation", isGitLabInstallation) {
		return nil, false
	}
	return map[string]any{"gitlab": out}, true
}

// optional copies key from in to out when it is set and valid, as zod's
// optional(): a missing key passes, a null or invalid one fails.
func optional(in, out map[string]any, key string, valid func(any) bool) bool {
	v, ok := in[key]
	if !ok {
		return true
	}
	if !valid(v) {
		return false
	}
	out[key] = v
	return true
}

// isGitLabInstallation checks { id: number, account: { id: number, name,
// avatarUrl } }.
func isGitLabInstallation(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	account, ok := m["account"].(map[string]any)
	return ok && isNumber(m["id"]) && isNumber(account["id"]) &&
		isString(account["name"]) && isString(account["avatarUrl"])
}

func isString(v any) bool { _, ok := v.(string); return ok }

func isNumber(v any) bool { _, ok := v.(float64); return ok }

// isURL is z.url(): an absolute url with a scheme and a host.
func isURL(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme != "" && (u.Host != "" || u.Opaque != "")
}
