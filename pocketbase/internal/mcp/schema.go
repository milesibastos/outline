package mcp

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The tools' input schemas are zod objects in the Node server. Schema
// describes the same inputs: it lists them as JSON Schema in tools/list and
// validates arguments with zod's rules and messages, so a client sees the
// same schema and the same errors.

// Kind is the type of a field.
type Kind int

const (
	String Kind = iota
	Integer
	Boolean
	StringArray
)

// Field is one property of a tool's input (a zod schema).
type Field struct {
	Name        string
	Kind        Kind
	Description string

	// Optional fields may be left out. Nullable fields may be null, which
	// is kept as an explicit nil.
	Optional, Nullable bool

	// EmptyAsMissing treats "" as left out (util.optionalString).
	EmptyAsMissing bool

	// Trim trims a string before it is checked.
	Trim bool

	// Coerce converts strings and booleans to numbers (z.coerce.number).
	Coerce bool

	// Min and Max bound an integer; MaxLength a string's length and the
	// number of items of an array.
	Min, Max  *int
	MaxLength int

	// Default is used when the field is left out.
	Default any

	// Enum lists the allowed values of a string.
	Enum []string

	// Format checks strings, and the items of a StringArray: "uuid".
	Format string

	// Check validates a string after the checks above, and returns zod's
	// message when it fails.
	Check func(string) string

	// JSON replaces the generated JSON Schema of the field, for unions.
	JSON map[string]any
}

// Int returns a pointer to n, for Field.Min and Field.Max.
func Int(n int) *int { return &n }

// Schema is a tool's input object.
type Schema []Field

// JSONSchema is the schema as z.toJSONSchema renders it for input.
func (s Schema) JSONSchema() map[string]any {
	props := map[string]any{}
	required := []string{}
	for _, f := range s {
		props[f.Name] = f.jsonSchema()
		if !f.Optional && f.Default == nil {
			required = append(required, f.Name)
		}
	}
	out := map[string]any{
		"$schema":    "https://json-schema.org/draft/2020-12/schema",
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func (f Field) jsonSchema() map[string]any {
	var out map[string]any
	if f.JSON != nil {
		out = maps.Clone(f.JSON)
	} else {
		out = f.typeSchema()
		if f.Nullable {
			out = map[string]any{"anyOf": []any{out, map[string]any{"type": "null"}}}
		}
	}
	if f.Description != "" {
		out["description"] = f.Description
	}
	if f.Default != nil {
		out["default"] = f.Default
	}
	return out
}

func (f Field) typeSchema() map[string]any {
	switch f.Kind {
	case Integer:
		out := map[string]any{"type": "integer"}
		if f.Min != nil {
			out["minimum"] = *f.Min
		}
		if f.Max != nil {
			out["maximum"] = *f.Max
		}
		return out
	case Boolean:
		return map[string]any{"type": "boolean"}
	case StringArray:
		items := formatSchema(map[string]any{"type": "string"}, f.Format)
		if len(f.Enum) > 0 {
			items["enum"] = f.Enum
		}
		out := map[string]any{"type": "array", "items": items}
		if f.MaxLength > 0 {
			out["maxItems"] = f.MaxLength
		}
		return out
	}
	out := formatSchema(map[string]any{"type": "string"}, f.Format)
	if len(f.Enum) > 0 {
		out["enum"] = f.Enum
	}
	if f.MaxLength > 0 {
		out["maxLength"] = f.MaxLength
	}
	return out
}

// uuidPattern is the pattern z.uuid() lists in JSON Schema.
const uuidPattern = `^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`

func formatSchema(out map[string]any, format string) map[string]any {
	if format == "uuid" {
		out["format"] = "uuid"
		out["pattern"] = uuidPattern
	}
	return out
}

// Args are validated tool arguments. A field left out has no key; a
// nullable field sent as null has a nil value.
type Args map[string]any

// Has reports whether the field was given (or has a default).
func (a Args) Has(name string) bool {
	_, ok := a[name]
	return ok
}

// copyTo sets the fields of body named by keys to the arguments given.
func (a Args) copyTo(body map[string]any, keys ...string) map[string]any {
	for _, key := range keys {
		if v, ok := a[key]; ok {
			body[key] = v
		}
	}
	return body
}

// String returns a string field, "" when it is missing or null.
func (a Args) String(name string) string {
	s, _ := a[name].(string)
	return s
}

// Int returns an integer field, or fallback when it is missing.
func (a Args) Int(name string, fallback int) int {
	if n, ok := a[name].(int); ok {
		return n
	}
	return fallback
}

// Bool returns a boolean field, false when it is missing.
func (a Args) Bool(name string) bool {
	b, _ := a[name].(bool)
	return b
}

// Strings returns a string array field.
func (a Args) Strings(name string) []string {
	s, _ := a[name].([]string)
	return s
}

// OptionalString returns a string field, nil when it is missing or null.
func (a Args) OptionalString(name string) *string {
	if s, ok := a[name].(string); ok {
		return &s
	}
	return nil
}

// Parse validates args against the schema, as zod's safeParse: unknown
// keys are dropped and every issue is reported, joined with ", " and
// prefixed with its path.
func (s Schema) Parse(args map[string]any) (Args, error) {
	out := Args{}
	var issues []string
	for _, f := range s {
		v, present := args[f.Name]
		value, ok, msg := f.parse(v, present)
		if msg != "" {
			issues = append(issues, msg)
			continue
		}
		if ok {
			out[f.Name] = value
		}
	}
	if len(issues) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(issues, ", "))
	}
	return out, nil
}

// parse checks one field. It returns the value, whether to keep it, and an
// issue when it is invalid.
func (f Field) parse(v any, present bool) (any, bool, string) {
	issue := func(path, msg string) (any, bool, string) {
		if path == "" {
			path = f.Name
		}
		return nil, false, path + ": " + msg
	}
	if s, ok := v.(string); ok && f.EmptyAsMissing && s == "" && f.Kind == String {
		return nil, false, ""
	}
	if !present {
		if f.Default != nil {
			return f.Default, true, ""
		}
		if f.Optional {
			return nil, false, ""
		}
		return issue("", "Invalid input: expected "+f.expected()+", received undefined")
	}
	if v == nil {
		if f.Nullable {
			return nil, true, ""
		}
		if f.Kind == Integer && f.Coerce {
			// Number(null) is 0.
			v = float64(0)
		} else {
			return issue("", "Invalid input: expected "+f.expected()+", received null")
		}
	}
	switch f.Kind {
	case Integer:
		n, msg := f.integer(v)
		if msg != "" {
			return issue("", msg)
		}
		return n, true, ""
	case Boolean:
		b, ok := v.(bool)
		if !ok {
			return issue("", "Invalid input: expected boolean, received "+typeName(v))
		}
		return b, true, ""
	case StringArray:
		items, ok := v.([]any)
		if !ok {
			return issue("", "Invalid input: expected array, received "+typeName(v))
		}
		if f.MaxLength > 0 && len(items) > f.MaxLength {
			return issue("", fmt.Sprintf("Too big: expected array to have <=%d items", f.MaxLength))
		}
		out := make([]string, len(items))
		for i, item := range items {
			s, ok := item.(string)
			msg := checkFormat(s, f.Format)
			if len(f.Enum) > 0 && !slices.Contains(f.Enum, s) {
				msg = f.enumIssue()
			}
			if !ok {
				msg = "Invalid input: expected string, received " + typeName(item)
			}
			if msg != "" {
				return issue(fmt.Sprintf("%s.%d", f.Name, i), msg)
			}
			out[i] = s
		}
		return out, true, ""
	}
	s, ok := v.(string)
	if !ok {
		return issue("", "Invalid input: expected string, received "+typeName(v))
	}
	if f.Trim {
		s = strings.TrimSpace(s)
	}
	if len(f.Enum) > 0 && !slices.Contains(f.Enum, s) {
		return issue("", f.enumIssue())
	}
	if f.MaxLength > 0 && utf8.RuneCountInString(s) > f.MaxLength {
		return issue("", fmt.Sprintf("Too big: expected string to have <=%d characters", f.MaxLength))
	}
	if msg := checkFormat(s, f.Format); msg != "" {
		return issue("", msg)
	}
	if f.Check != nil {
		if msg := f.Check(s); msg != "" {
			return issue("", msg)
		}
	}
	return s, true, ""
}

// enumIssue is zod's message for a value outside the enum.
func (f Field) enumIssue() string {
	quoted := make([]string, len(f.Enum))
	for i, e := range f.Enum {
		quoted[i] = strconv.Quote(e)
	}
	return "Invalid option: expected one of " + strings.Join(quoted, "|")
}

func (f Field) expected() string {
	switch f.Kind {
	case Integer:
		return "number"
	case Boolean:
		return "boolean"
	case StringArray:
		return "array"
	}
	return "string"
}

// integer reads a number as z.number().int(), converting strings and
// booleans first when the field coerces.
func (f Field) integer(v any) (int, string) {
	var n float64
	switch v := v.(type) {
	case float64:
		n = v
	case int:
		n = float64(v)
	case string:
		if !f.Coerce {
			return 0, "Invalid input: expected number, received string"
		}
		n = jsNumber(v)
	case bool:
		if !f.Coerce {
			return 0, "Invalid input: expected number, received boolean"
		}
		if v {
			n = 1
		}
	default:
		if !f.Coerce {
			return 0, "Invalid input: expected number, received " + typeName(v)
		}
		n = math.NaN()
	}
	if math.IsNaN(n) {
		return 0, "Invalid input: expected number, received NaN"
	}
	if math.IsInf(n, 0) || n != math.Trunc(n) || math.Abs(n) > maxSafeInteger {
		return 0, "Invalid input: expected int, received number"
	}
	if f.Min != nil && n < float64(*f.Min) {
		return 0, fmt.Sprintf("Too small: expected number to be >=%d", *f.Min)
	}
	if f.Max != nil && n > float64(*f.Max) {
		return 0, fmt.Sprintf("Too big: expected number to be <=%d", *f.Max)
	}
	return int(n), ""
}

const maxSafeInteger = 1<<53 - 1

// jsNumber is Number(s) for a string.
func jsNumber(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseFloat(s, 64); (err == nil || errors.Is(err, strconv.ErrRange)) && !strings.ContainsAny(s, "_pP") {
		// ParseFloat also reads "inf" and "infinity" in any case, where
		// Number only reads "Infinity". Out of range values are ±Infinity,
		// as in JavaScript.
		if math.IsInf(n, 0) && !strings.ContainsAny(s, "0123456789") && strings.TrimLeft(s, "+-") != "Infinity" {
			return math.NaN()
		}
		return n
	}
	lower := strings.ToLower(s)
	for prefix, base := range map[string]int{"0x": 16, "0o": 8, "0b": 2} {
		if rest, ok := strings.CutPrefix(lower, prefix); ok {
			if n, err := strconv.ParseUint(rest, base, 64); err == nil {
				return float64(n)
			}
		}
	}
	return math.NaN()
}

// uuidFormat is z.uuid()'s check: an RFC 9562 UUID of version 1 to 8, or
// the nil or max UUID, as the pattern listed in JSON Schema says.
var uuidFormat = regexp.MustCompile(uuidPattern)

func checkFormat(s, format string) string {
	if format != "uuid" {
		return ""
	}
	if !uuidFormat.MatchString(s) {
		return "Invalid UUID"
	}
	return ""
}

// typeName is the received type in zod's messages.
func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case float64, int:
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	}
	return "object"
}
