// Package filter ports Outline's filter DSL (shared/helpers/FilterHelper.ts
// and server/models/helpers/Filters.ts): a tree of conditions and AND/OR
// groups sent as the "filters" body parameter of list endpoints, validated
// against a field allowlist and turned into a SQL where clause.
//
// Outline's columns are NULL where PocketBase stores "", so null checks
// compare with "", and comparisons skip "" values as SQL skips NULLs.
package filter

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Limits are FilterValidation.
const (
	maxDepth    = 5
	maxInValues = 100
	maxNodes    = 50
)

// Kind is the column type of a filterable field.
type Kind string

const (
	UUID    Kind = "uuid"
	String  Kind = "string"
	Number  Kind = "number"
	Boolean Kind = "boolean"
	Date    Kind = "date"
)

// Field is a filterable field: its kind, and optionally the operators and
// values it accepts and how it maps onto the table.
type Field struct {
	Kind      Kind
	Operators []string
	Values    []string

	// Column is the column the field compares, when it is not the field's
	// name (collectionId is outlineCollectionId).
	Column string

	// Match builds the condition of a field that is not a plain column, such
	// as an array membership. It gets the values of an eq or in condition,
	// so its Operators must be limited to those. Bind the values as
	// parameters, as dbx.In does.
	Match func(values []string) dbx.Expression
}

// Schema maps the allowed field names to their definitions.
type Schema map[string]Field

// Node is a filter expression: a condition (Field set) or a group (Filters
// set).
type Node struct {
	Field    string          `json:"field,omitempty"`
	Operator string          `json:"operator"`
	Value    json.RawMessage `json:"value,omitempty"`
	Filters  []Node          `json:"filters,omitempty"`

	group bool
}

// Condition returns a condition node, for filters built by the server.
func Condition(field, operator string, value any) Node {
	n := Node{Field: field, Operator: operator}
	if value != nil {
		n.Value, _ = json.Marshal(value)
	}
	return n
}

func (n *Node) UnmarshalJSON(data []byte) error {
	type plain Node
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if err := json.Unmarshal(data, (*plain)(n)); err != nil {
		return err
	}
	_, n.group = raw["filters"]
	return nil
}

var (
	comparisonOperators = []string{
		"eq", "neq", "lt", "lte", "gt", "gte",
		"contains", "startsWith", "endsWith", "containsStrict", "startsWithStrict", "endsWithStrict",
		"in", "notIn", "isNull", "isNotNull",
	}
	stringOperators = []string{"contains", "startsWith", "endsWith", "containsStrict", "startsWithStrict", "endsWithStrict"}
	rangeOperators  = []string{"gt", "gte", "lt", "lte"}

	durationRe = regexp.MustCompile(`^-?P(?:(\d+W)|((?:\d+Y)?(?:\d+M)?(?:\d+D)?)(T(?:\d+H)?(?:\d+M)?(?:\d+S)?)?)$`)
	dateRe     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

	// dateTimeRe is z.iso.datetime({offset: true}).
	dateTimeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})$`)

	// dateLayouts parse every value dateRe and dateTimeRe accept: seconds
	// and their fraction are optional, and offsets take an optional colon.
	// Fractional seconds are read even though no layout spells them.
	dateLayouts = []string{
		"2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05Z0700",
		"2006-01-02T15:04Z07:00", "2006-01-02T15:04Z0700",
		time.DateOnly,
	}

	// sqlOperators are the comparisons written as SQL operators.
	sqlOperators = map[string]string{"eq": "=", "neq": "!=", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}
)

// Parse reads the "filters" list of a request against the schema, with
// createFilterSchema's validation and messages.
func Parse(raw json.RawMessage, s Schema) ([]Node, error) {
	var nodes []Node
	if err := json.Unmarshal(raw, &nodes); err != nil {
		return nil, api.ValidationError("filters: Invalid input")
	}
	if len(nodes) == 0 {
		return nil, api.ValidationError("filters: Too small: expected array to have >=1 items")
	}
	total := 0
	for i := range nodes {
		if err := s.validate(&nodes[i], fmt.Sprintf("filters.%d", i)); err != nil {
			return nil, err
		}
		s.canonicalize(&nodes[i])
		if depth(nodes[i]) > maxDepth {
			return nil, api.ValidationError("filters.%d: filter nesting depth exceeds maximum of %d", i, maxDepth)
		}
		n := count(nodes[i])
		if n > maxNodes {
			return nil, api.ValidationError("filters.%d: filter contains more than the maximum of %d conditions", i, maxNodes)
		}
		total += n
	}
	if total > maxNodes {
		return nil, api.ValidationError("filters: filters contain more than the maximum of %d conditions", maxNodes)
	}

	// Postgres refuses these when it runs the query, after every filter
	// was validated.
	now := time.Now().UTC()
	for i := range nodes {
		if !s.inRange(&nodes[i], now) {
			return nil, api.ValidationError("Date value in request is out of range")
		}
	}
	return nodes, nil
}

// inRange reports whether Postgres can compare every date of n: relative
// dates must be InRange, and absolute ones, which Sequelize sends in UTC,
// must not fall before year 1, as Postgres has no year 0.
func (s Schema) inRange(n *Node, now time.Time) bool {
	if n.group {
		return !slices.ContainsFunc(n.Filters, func(f Node) bool { return !s.inRange(&f, now) })
	}
	var value any
	if s[n.Field].Kind != Date || json.Unmarshal(n.Value, &value) != nil {
		return true
	}
	for _, v := range stringValues(value) {
		if isRelative(n.Operator, v) {
			if !InRange(now, v) {
				return false
			}
			continue
		}
		if t, ok := parseDate(v); ok && t.UTC().Year() < 1 {
			return false
		}
	}
	return true
}

// canonicalize rewrites the values of uuid fields in the lowercase form ids
// are stored in, as Postgres compares uuids in any letter case. Values,
// TopLevelEq and Match read the values as sent, so they must be canonical.
// n must have passed validate.
func (s Schema) canonicalize(n *Node) {
	if n.group {
		for i := range n.Filters {
			s.canonicalize(&n.Filters[i])
		}
		return
	}
	if s[n.Field].Kind != UUID || len(n.Value) == 0 {
		return
	}
	var value any
	if err := json.Unmarshal(n.Value, &value); err != nil || value == nil {
		return
	}
	switch v := value.(type) {
	case string:
		if id, ok := urls.CanonicalUUID(v); ok {
			value = id
		}
	case []any:
		for i, e := range v {
			if str, ok := e.(string); ok {
				if id, ok := urls.CanonicalUUID(str); ok {
					v[i] = id
				}
			}
		}
	}
	if raw, err := json.Marshal(value); err == nil {
		n.Value = raw
	}
}

func depth(n Node) int {
	if !n.group {
		return 1
	}
	d := 0
	for _, f := range n.Filters {
		d = max(d, depth(f))
	}
	return 1 + d
}

func count(n Node) int {
	total := 1
	for _, f := range n.Filters {
		total += count(f)
	}
	return total
}

func (s Schema) validate(n *Node, path string) error {
	if n.group {
		if n.Operator != "AND" && n.Operator != "OR" {
			return api.ValidationError("%s.operator: Invalid option: expected one of \"AND\"|\"OR\"", path)
		}
		if len(n.Filters) == 0 || len(n.Filters) > maxNodes {
			return api.ValidationError("%s.filters: Invalid input", path)
		}
		for i := range n.Filters {
			if err := s.validate(&n.Filters[i], fmt.Sprintf("%s.filters.%d", path, i)); err != nil {
				return err
			}
		}
		return nil
	}

	spec, ok := s[n.Field]
	if !ok {
		return api.ValidationError("%s.field: Invalid option", path)
	}
	if !slices.Contains(comparisonOperators, n.Operator) {
		return api.ValidationError("%s.operator: Invalid option", path)
	}
	if spec.Operators != nil && !slices.Contains(spec.Operators, n.Operator) {
		return api.ValidationError("%s.operator: operator '%s' is not supported for field '%s'", path, n.Operator, n.Field)
	}
	hasValue := len(n.Value) > 0 && string(n.Value) != "null"

	if n.Operator == "isNull" || n.Operator == "isNotNull" {
		if hasValue {
			return api.ValidationError("%s.value: value must not be provided for operator '%s'", path, n.Operator)
		}
		return nil
	}
	if !hasValue {
		return api.ValidationError("%s.value: value is required for operator '%s'", path, n.Operator)
	}
	var value any
	if err := json.Unmarshal(n.Value, &value); err != nil {
		return api.ValidationError("%s.value: Invalid input", path)
	}

	if n.Operator == "in" || n.Operator == "notIn" {
		values, ok := value.([]any)
		if !ok || len(values) == 0 {
			return api.ValidationError("%s.value: value must be a non-empty array for operator '%s'", path, n.Operator)
		}
		if len(values) > maxInValues {
			return api.ValidationError("%s.value: value must contain at most %d entries for operator '%s'", path, maxInValues, n.Operator)
		}
		for _, v := range values {
			if !matchesKind(spec.Kind, v, n.Operator) {
				return api.ValidationError("%s.value: value must contain only valid %s entries for field '%s'", path, spec.Kind, n.Field)
			}
		}
		for _, v := range values {
			if !spec.allows(v) {
				return api.ValidationError("%s.value: value must contain only %s for field '%s'", path, strings.Join(spec.Values, ", "), n.Field)
			}
		}
		return nil
	}
	if _, ok := value.([]any); ok {
		return api.ValidationError("%s.value: value must not be an array for operator '%s'", path, n.Operator)
	}
	if slices.Contains(stringOperators, n.Operator) {
		if _, ok := value.(string); !ok {
			return api.ValidationError("%s.value: value must be a string for operator '%s'", path, n.Operator)
		}
		if spec.Kind != String || spec.Values != nil {
			return api.ValidationError("%s.operator: operator '%s' is only valid for text fields, not field '%s'", path, n.Operator, n.Field)
		}
		return nil
	}
	if !matchesKind(spec.Kind, value, n.Operator) {
		return api.ValidationError("%s.value: value must be a valid %s for field '%s'", path, spec.Kind, n.Field)
	}
	if !spec.allows(value) {
		return api.ValidationError("%s.value: value must be one of %s for field '%s'", path, strings.Join(spec.Values, ", "), n.Field)
	}
	return nil
}

func (f Field) allows(v any) bool {
	if f.Values == nil {
		return true
	}
	s, ok := v.(string)
	return ok && slices.Contains(f.Values, s)
}

// matchesKind is scalarMatchesKind.
func matchesKind(kind Kind, v any, operator string) bool {
	switch kind {
	case UUID:
		s, ok := v.(string)
		if !ok {
			return false
		}
		_, ok = urls.CanonicalUUID(s)
		return ok
	case String:
		_, ok := v.(string)
		return ok
	case Number:
		_, ok := v.(float64)
		return ok
	case Boolean:
		_, ok := v.(bool)
		return ok
	case Date:
		s, ok := v.(string)
		if !ok {
			return false
		}
		if isRelative(operator, s) {
			return true
		}

		// z.iso.date() and z.iso.datetime() refuse days, months and times
		// that do not exist, such as 2024-02-30.
		_, ok = ParseISODate(s)
		return ok
	}
	return false
}

// IsDuration is isISO8601Duration.
func IsDuration(s string) bool {
	m := durationRe.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	if m[1] != "" {
		return true
	}
	if m[3] == "T" {
		return false
	}
	return m[2] != "" || len(m[3]) > 1
}

// FromDuration returns t moved by a signed ISO 8601 duration, like
// dateFromDuration's now() ± interval. s must be a duration IsDuration
// accepts; see InRange for the ones Postgres refuses.
func FromDuration(t time.Time, s string) time.Time {
	t, _ = fromDuration(t, s)
	return t
}

// InRange reports whether Postgres can compute now() ± the duration from
// t: an interval whose months and days fit 32 bits and whose time fits 64
// bits of microseconds, landing on a timestamp from 4714-11-24 BC to the
// end of 294276 AD. Outline answers the others with "Date value in request
// is out of range".
func InRange(t time.Time, s string) bool {
	_, ok := fromDuration(t, s)
	return ok
}

const (
	// maxDurationNumber is the largest number Postgres reads in a
	// duration.
	maxDurationNumber int64 = 1_000_000_000_000_000

	// maxIntervalSeconds is the longest time part of a Postgres interval,
	// which counts microseconds in 64 bits.
	maxIntervalSeconds int64 = math.MaxInt64 / 1_000_000
)

var (
	// minTimestamp and endTimestamp bound Postgres's timestamps: from
	// 4714-11-24 BC (year -4713) up to, not including, 294277 AD.
	minTimestamp = time.Date(-4713, 11, 24, 0, 0, 0, 0, time.UTC)
	endTimestamp = time.Date(294277, 1, 1, 0, 0, 0, 0, time.UTC)
)

// fromDuration is now() ± interval as Postgres computes it: the duration
// is read into the months, days and seconds of an interval, which are
// added in that order. It reports false when Postgres refuses the
// interval or the timestamp it lands on.
func fromDuration(t time.Time, s string) (time.Time, bool) {
	sign := int64(1)
	if strings.HasPrefix(s, "-") {
		sign, s = -1, s[1:]
	}
	s = strings.TrimPrefix(s, "P")
	inTime := false
	var num, months, days, secs int64
	for _, r := range s {
		switch {
		case r == 'T':
			inTime = true
		case r >= '0' && r <= '9':
			if num = num*10 + int64(r-'0'); num > maxDurationNumber {
				return t, false
			}
		default:
			n := sign * num
			num = 0
			switch {
			case r == 'Y':
				months += 12 * n
			case r == 'M' && !inTime:
				months += n
			case r == 'W':
				days += 7 * n
			case r == 'D':
				days += n
			case r == 'H':
				secs += 3600 * n
			case r == 'M':
				secs += 60 * n
			case r == 'S':
				secs += n
			}
		}
	}
	if !fitsInt32(months) || !fitsInt32(days) || secs > maxIntervalSeconds || secs < -maxIntervalSeconds {
		return t, false
	}
	t = addSeconds(addMonths(t, months).AddDate(0, 0, int(days)), secs)
	utc := t.UTC()
	return t, !utc.Before(minTimestamp) && utc.Before(endTimestamp)
}

func fitsInt32(n int64) bool {
	return n >= math.MinInt32 && n <= math.MaxInt32
}

// addMonths is the month step of timestamp + interval: the day of month
// is kept, or becomes the last day of the month reached when that month
// is shorter, so March 31 less a month is the end of February.
func addMonths(t time.Time, months int64) time.Time {
	if months == 0 {
		return t
	}
	y, m, d := t.Date()
	total := int64(y)*12 + int64(m) - 1 + months
	year, month := total/12, total%12
	if month < 0 {
		year, month = year-1, month+12
	}
	first := time.Date(int(year), time.Month(month)+1, 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(d, last)-1)
}

// addSeconds adds elapsed seconds as Postgres adds an interval's time:
// whole days go through AddDate, as a time.Duration overflows past 292
// years, in UTC so that a daylight saving change does not shorten them.
func addSeconds(t time.Time, secs int64) time.Time {
	return t.UTC().AddDate(0, 0, int(secs/86400)).Add(time.Duration(secs%86400) * time.Second).In(t.Location())
}

// isRelative reports whether a date value is a duration from now, which
// only the range operators take.
func isRelative(operator, s string) bool {
	return slices.Contains(rangeOperators, operator) && IsDuration(s)
}

// Combine is combineFilters: the list ANDed into one expression, or nil.
func Combine(nodes []Node) *Node {
	return Join("AND", nodes)
}

// Join returns the nodes joined by operator (AND or OR): nil for none,
// the node itself for one, else a group.
func Join(operator string, nodes []Node) *Node {
	switch len(nodes) {
	case 0:
		return nil
	case 1:
		return &nodes[0]
	}
	g := Group(operator, nodes...)
	return &g
}

// Group returns a group node, for filters built by the server.
func Group(operator string, nodes ...Node) Node {
	return Node{Operator: operator, Filters: nodes, group: true}
}

// Values is collectEqValues: the values of the field's eq and in
// conditions anywhere in the expression.
func Values(n *Node, field string) []string {
	if n == nil {
		return nil
	}
	if n.group {
		var out []string
		for i := range n.Filters {
			out = append(out, Values(&n.Filters[i], field)...)
		}
		return out
	}
	if n.Field != field || (n.Operator != "eq" && n.Operator != "in") {
		return nil
	}
	var value any
	_ = json.Unmarshal(n.Value, &value)
	return stringValues(value)
}

// TopLevelEq is extractTopLevelEqValue: the value of the field's single eq
// condition at the root or in a root AND group, or "".
func TopLevelEq(n *Node, field string) string {
	if n == nil {
		return ""
	}
	leaves := []Node{*n}
	if n.group {
		if n.Operator != "AND" {
			return ""
		}
		leaves = n.Filters
	}
	var match []Node
	for _, l := range leaves {
		if !l.group && l.Field == field {
			match = append(match, l)
		}
	}
	if len(match) != 1 || match[0].Operator != "eq" {
		return ""
	}
	var value any
	_ = json.Unmarshal(match[0].Value, &value)
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

// stringValues returns a scalar or list value as strings.
func stringValues(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// HasField is hasFieldInFilter.
func HasField(n *Node, field string) bool {
	if n == nil {
		return false
	}
	if n.group {
		return slices.ContainsFunc(n.Filters, func(f Node) bool { return HasField(&f, field) })
	}
	return n.Field == field
}

// Where is buildWhere for an expression Parse validated against s. Values
// are converted to what the column stores by the field's kind.
func Where(n *Node, s Schema) dbx.Expression {
	b := &builder{schema: s, now: time.Now().UTC()}
	return b.where(n)
}

type builder struct {
	schema Schema
	now    time.Time
	n      int
}

func (b *builder) where(n *Node) dbx.Expression {
	if n.group {
		exps := make([]dbx.Expression, len(n.Filters))
		for i := range n.Filters {
			exps[i] = b.where(&n.Filters[i])
		}
		if n.Operator == "OR" {
			return dbx.Or(exps...)
		}
		return dbx.And(exps...)
	}
	return b.leaf(n)
}

func (b *builder) param() string {
	b.n++
	return "f" + strconv.Itoa(b.n)
}

func (b *builder) leaf(n *Node) dbx.Expression {
	spec := b.schema[n.Field]
	col, kind := n.Field, spec.Kind
	if spec.Column != "" {
		col = spec.Column
	}
	col = "[[" + col + "]]"
	var value any
	_ = json.Unmarshal(n.Value, &value)
	if spec.Match != nil {
		return spec.Match(stringValues(value))
	}

	switch n.Operator {
	case "isNull":
		return dbx.NewExp(col + " = ''")
	case "isNotNull":
		return dbx.NewExp(col + " != ''")
	case "contains", "startsWith", "endsWith", "containsStrict", "startsWithStrict", "endsWithStrict":
		return b.match(col, n.Operator, value.(string))
	case "in", "notIn":
		values := value.([]any)
		for i, v := range values {
			values[i] = b.scalar(kind, n.Operator, v)
		}
		if n.Operator == "in" {
			return dbx.In(col, values...)
		}
		return dbx.And(dbx.NewExp(col+" != ''"), dbx.NotIn(col, values...))
	}

	p := b.param()
	exp := dbx.NewExp(col+" "+sqlOperators[n.Operator]+" {:"+p+"}", dbx.Params{p: b.scalar(kind, n.Operator, value)})
	if n.Operator == "eq" {
		return exp
	}

	// SQL comparisons never match NULL, which PocketBase stores as "".
	return dbx.And(dbx.NewExp(col+" != ''"), exp)
}

// scalar converts a value to what the column stores: uuids in lowercase,
// booleans as 0/1, and dates and durations in PocketBase's datetime format.
func (b *builder) scalar(kind Kind, operator string, v any) any {
	switch kind {
	case UUID:
		if id, ok := urls.CanonicalUUID(v.(string)); ok {
			return id
		}
	case Boolean:
		if v == true {
			return 1
		}
		return 0
	case Date:
		s := v.(string)
		if isRelative(operator, s) {
			return storedDate(FromDuration(b.now, s))
		}
		if t, ok := parseDate(s); ok {
			return storedDate(t)
		}
		return s
	}
	return v
}

// storedDate is t in PocketBase's datetime format, which is in UTC. Stored
// dates compare as text, so a UTC date outside years 1 to 9999, which
// Postgres would compare, is clamped to the first or last one: it matches
// the same rows.
func storedDate(t time.Time) string {
	t = t.UTC()
	switch {
	case t.Year() < 1:
		t = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	case t.Year() > 9999:
		t = time.Date(9999, 12, 31, 23, 59, 59, 999e6, time.UTC)
	}
	dt, _ := types.ParseDateTime(t)
	return dt.String()
}

// ParseISODate parses a value that z.iso.date() or
// z.iso.datetime({ offset: true }) accepts.
func ParseISODate(s string) (time.Time, bool) {
	if !dateRe.MatchString(s) && !dateTimeRe.MatchString(s) {
		return time.Time{}, false
	}
	return parseDate(s)
}

// parseDate parses a date or datetime that matchesKind accepted.
func parseDate(s string) (time.Time, bool) {
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// match is the iLike and like patterns, with instr and substr so the
// value needs no escaping. lower() folds ASCII only, as SQLite's LIKE does.
func (b *builder) match(col, operator, value string) dbx.Expression {
	p := b.param()
	params := dbx.Params{p: value}
	target, needle := col, "{:"+p+"}"
	if !strings.HasSuffix(operator, "Strict") {
		target, needle = "lower("+col+")", "lower({:"+p+"})"
	}
	switch strings.TrimSuffix(operator, "Strict") {
	case "startsWith":
		return dbx.NewExp("substr("+target+", 1, length("+needle+")) = "+needle, params)
	case "endsWith":
		return dbx.NewExp("length("+target+") >= length("+needle+") AND substr("+target+", length("+target+") - length("+needle+") + 1) = "+needle, params)
	}
	return dbx.NewExp("instr("+target+", "+needle+") > 0", params)
}
