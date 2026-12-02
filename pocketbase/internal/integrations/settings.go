package integrations

import (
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
	res := settingsSchema(in)
	if !res.ok() {
		key := res.key
		if key == "" {
			key = "settings"
		}
		return nil, api.ValidationError("%s: %s", key, res.msg)
	}
	out, _ := res.value.(map[string]any)
	return out, nil
}

// settingsSchema is the union, nested as schema.ts chains it with or():
// an embed url, a Slack post, analytics, a service team id, then the
// plugins' schemas. zod reports a failed union level by level.
var settingsSchema = union(
	union(
		union(
			union(
				object(required("url", urlSchema)),
				object(required("url", urlSchema), required("channel", stringSchema), required("channelId", stringSchema)),
			),
			object(required("measurementId", stringSchema), optional("instanceUrl", urlSchema), optional("scriptName", stringSchema)),
		),
		object(required("serviceTeamId", stringSchema)),
	),
	pluginSettings,
)

// pluginSchemas are the schemas plugins register with their
// Hook.IntegrationSettings, by service: plugins/diagrams and
// GitLabSettingsSchema.
var pluginSchemas = map[string]schema{
	"diagrams": object(required("diagrams", object(required("url", urlSchema)))),
	"gitlab": object(required("gitlab", object(
		optional("url", urlSchema),
		optional("installation", object(
			required("id", numberSchema),
			required("account", object(
				required("id", numberSchema),
				required("name", stringSchema),
				required("avatarUrl", stringSchema),
			)),
		)),
	))),
}

// pluginSettings is the union of the plugins' schemas, tried in the order
// the plugins load (present.IntegrationPlugins).
func pluginSettings(v any) result {
	var options []schema
	for _, p := range present.IntegrationPlugins {
		if s, ok := pluginSchemas[p.Service]; ok {
			options = append(options, s)
		}
	}
	if len(options) == 0 {
		return invalidInput
	}
	return union(options...)(v)
}

// result is what a schema makes of a value, as zod reports it: the value it
// keeps, or its first issue, as the last key of the issue's path and a
// message. A value that only failed a format check, such as an invalid url,
// has not aborted: a union reports that issue when no option parsed and it
// is the only option that did not abort.
type result struct {
	value   any
	key     string
	msg     string
	aborted bool
}

func (r result) ok() bool { return r.msg == "" }

// invalidInput is a missing key, a value of the wrong type, or a union that
// no option parsed. It aborts.
var invalidInput = result{msg: "Invalid input", aborted: true}

// schema is a zod schema of a settings value.
type schema func(v any) result

// field is a key of a zod object.
type field struct {
	name     string
	schema   schema
	optional bool
}

// required is a key that must be set.
func required(name string, s schema) field { return field{name: name, schema: s} }

// optional is a key that may be missing, as zod's optional(): a missing key
// passes, a null one fails.
func optional(name string, s schema) field { return field{name: name, schema: s, optional: true} }

// object is z.object: it checks its keys in order and keeps only those.
func object(fields ...field) schema {
	return func(v any) result {
		in, ok := v.(map[string]any)
		if !ok {
			return invalidInput
		}
		out := map[string]any{}
		var failed result
		for _, f := range fields {
			fv, set := in[f.name]
			if !set && f.optional {
				continue
			}
			r := f.schema(fv)
			if r.ok() {
				out[f.name] = r.value
				continue
			}
			if r.key == "" {
				r.key = f.name
			}
			if failed.ok() {
				failed = r
			}
			failed.aborted = failed.aborted || r.aborted
		}
		if !failed.ok() {
			return failed
		}
		return result{value: out}
	}
}

// union is z.union: the first option that parses wins. Otherwise it fails
// with the issue of the only option that did not abort, or else as an
// invalid input.
func union(options ...schema) schema {
	return func(v any) result {
		var continued []result
		for _, o := range options {
			r := o(v)
			if r.ok() {
				return r
			}
			if !r.aborted {
				continued = append(continued, r)
			}
		}
		if len(continued) == 1 {
			return continued[0]
		}
		return invalidInput
	}
}

func stringSchema(v any) result {
	if _, ok := v.(string); !ok {
		return invalidInput
	}
	return result{value: v}
}

func numberSchema(v any) result {
	if _, ok := v.(float64); !ok {
		return invalidInput
	}
	return result{value: v}
}

// urlSchema is z.url(): a string whose format check does not abort.
func urlSchema(v any) result {
	s, ok := v.(string)
	if !ok {
		return invalidInput
	}
	if !api.IsURL(s) {
		return result{msg: "Invalid URL"}
	}
	return result{value: s}
}
