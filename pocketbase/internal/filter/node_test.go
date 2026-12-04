package filter_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	_ "ganigeorgiev.com/pocketbase/pocketbase/core" // registers the sqlite driver

	"github.com/milesibastos/outline/pocketbase/internal/filter"
)

// The tests below port server/models/helpers/Filters.test.ts. Node checks
// the Sequelize where objects buildWhere returns; Go runs the SQL that Where
// builds against a table, so each case asserts the rows it matches instead.
// Subtests are named after the Node cases.

// rows are the rows of the test table, by id. Dates are relative to now so
// that durations have something to match.
func rows(now time.Time) []map[string]any {
	at := func(d time.Duration) string { return now.Add(d).Format("2006-01-02 15:04:05.000Z") }
	day := 24 * time.Hour
	return []map[string]any{
		{"id": "first", "title": "First document", "createdAt": "2023-06-01 00:00:00.000Z", "updatedAt": at(-3 * day), "dueDate": at(3 * day), "count": 1},
		{"id": "second", "title": "Second document", "createdAt": "2024-06-01 00:00:00.000Z", "updatedAt": at(-10 * day), "dueDate": at(10 * day), "count": 5, "templateId": "t1"},
		{"id": "percent", "title": "50% off", "updatedAt": at(-40 * day), "dueDate": at(40 * day), "count": 10, "templateId": "t2"},
		{"id": "digits", "title": "5050", "updatedAt": at(-40 * day), "publishedAt": at(-day)},
		{"id": "underscore", "title": "a_b", "publishedAt": at(-day)},
		{"id": "letter", "title": "axb", "publishedAt": at(-day)},
		{"id": "backslash", "title": `a\b`, "publishedAt": at(-day)},
		{"id": "greeting", "title": "Hi there", "publishedAt": at(-day)},
		{"id": "end", "title": "The End", "publishedAt": at(-day)},
		{"id": "duration", "title": "P1D", "publishedAt": at(-day)},
		{"id": "empty", "title": ""},
	}
}

// schema allows every column of the table. templateId is a string, as the
// Node cases use short ids.
var schema = filter.Schema{
	"title":       {Kind: filter.String},
	"templateId":  {Kind: filter.String},
	"createdAt":   {Kind: filter.Date},
	"updatedAt":   {Kind: filter.Date},
	"publishedAt": {Kind: filter.Date},
	"dueDate":     {Kind: filter.Date},
	"count":       {Kind: filter.Number},
}

// openDB opens an empty in-memory database with the queries run.
func openDB(t *testing.T, queries ...string) *dbx.DB {
	t.Helper()
	db, err := dbx.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}

	// Every connection to :memory: is a new database.
	db.DB().SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	for _, q := range queries {
		if _, err := db.NewQuery(q).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

type table struct{ *dbx.DB }

// newTable holds rows. Columns default to "", as PocketBase stores NULL,
// and count to 20.
func newTable(t *testing.T) table {
	t.Helper()
	db := openDB(t, `CREATE TABLE docs (id TEXT, title TEXT NOT NULL DEFAULT '', templateId TEXT NOT NULL DEFAULT '',
		createdAt TEXT NOT NULL DEFAULT '', updatedAt TEXT NOT NULL DEFAULT '', publishedAt TEXT NOT NULL DEFAULT '',
		dueDate TEXT NOT NULL DEFAULT '', count NUMERIC NOT NULL DEFAULT 20)`)
	for _, r := range rows(time.Now().UTC()) {
		if _, err := db.Insert("docs", dbx.Params(r)).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	return table{db}
}

// match returns the ids of the rows the filter list matches, sorted.
func (tb table) match(t *testing.T, filters string) []string {
	t.Helper()
	var ids []string
	if err := tb.Select("id").From("docs").Where(where(t, parse(t, filters), schema)).OrderBy("id").Column(&ids); err != nil {
		t.Fatalf("%s: %v", filters, err)
	}
	return ids
}

func (tb table) expect(t *testing.T, filters string, want ...string) {
	t.Helper()
	want = slices.Sorted(slices.Values(want))
	if got := tb.match(t, filters); !slices.Equal(got, want) {
		t.Errorf("%s matched %v, want %v", filters, got, want)
	}
}

// parse reads one filter expression, or a list, combined.
func parse(t *testing.T, filters string) *filter.Node {
	t.Helper()
	if !strings.HasPrefix(filters, "[") {
		filters = "[" + filters + "]"
	}
	nodes, err := filter.Parse(json.RawMessage(filters), schema)
	if err != nil {
		t.Fatalf("%s: %v", filters, err)
	}
	return filter.Combine(nodes)
}

func rejects(t *testing.T, s filter.Schema, filters string) {
	t.Helper()
	if _, err := filter.Parse(json.RawMessage(filters), s); err == nil {
		t.Errorf("%s was accepted", filters)
	}
}

func TestBuildWhere(t *testing.T) {
	tb := newTable(t)

	// others are the rows without a count of their own, which is 20.
	others := []string{"digits", "underscore", "letter", "backslash", "greeting", "end", "duration", "empty"}

	t.Run("converts an eq leaf to Op.eq", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"eq","value":"First document"}`, "first")
	})
	t.Run("converts contains to a wildcarded iLike with escaped pattern chars", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"contains","value":"50%"}`, "percent")
		tb.expect(t, `{"field":"title","operator":"contains","value":"DOCUMENT"}`, "first", "second")
	})
	t.Run("converts startsWith to a trailing-wildcard iLike", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"startsWith","value":"hi"}`, "greeting")
	})
	t.Run("converts endsWith to a leading-wildcard iLike", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"endsWith","value":"END"}`, "end")
	})
	t.Run("converts in to Op.in", func(t *testing.T) {
		tb.expect(t, `{"field":"templateId","operator":"in","value":["t1","t2"]}`, "second", "percent")
	})
	t.Run("converts neq to Op.ne", func(t *testing.T) {
		// Like SQL's <> on NULL, rows without a template never match.
		tb.expect(t, `{"field":"templateId","operator":"neq","value":"t1"}`, "percent")
	})
	t.Run("converts lt/lte/gt/gte", func(t *testing.T) {
		tb.expect(t, `{"field":"count","operator":"lt","value":5}`, "first")
		tb.expect(t, `{"field":"count","operator":"lte","value":5}`, "first", "second")
		tb.expect(t, `{"field":"count","operator":"gt","value":10}`, others...)
		tb.expect(t, `{"field":"count","operator":"gte","value":10}`, append(others, "percent")...)
	})
	t.Run("converts notIn to Op.notIn", func(t *testing.T) {
		tb.expect(t, `{"field":"templateId","operator":"notIn","value":["t1"]}`, "percent")
	})
	t.Run("escapes backslashes in like values", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"contains","value":"a\\b"}`, "backslash")
	})
	t.Run("leaves like values without special chars unmodified", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"endsWith","value":"there"}`, "greeting")
	})
	t.Run("handles empty-string contains", func(t *testing.T) {
		all := tb.match(t, `{"field":"title","operator":"isNotNull"}`)
		tb.expect(t, `{"field":"title","operator":"contains","value":""}`, append(all, "empty")...)
	})
	t.Run("converts a positive duration value on gte to a now()+interval literal", func(t *testing.T) {
		tb.expect(t, `{"field":"dueDate","operator":"lte","value":"P7D"}`, "first")
	})
	t.Run("converts a negative duration value on gte to a now()-interval literal", func(t *testing.T) {
		tb.expect(t, `{"field":"updatedAt","operator":"gte","value":"-P7D"}`, "first")
	})
	t.Run("compares durations past year 9999 as Postgres does", func(t *testing.T) {
		tb.expect(t, `{"field":"updatedAt","operator":"gte","value":"-P3000Y"}`, "first", "second", "percent", "digits")
		tb.expect(t, `{"field":"dueDate","operator":"gte","value":"P9000Y"}`)

		// The offset moves this date into year 10000 in UTC.
		tb.expect(t, `{"field":"createdAt","operator":"lt","value":"9999-12-31T23:00:00-02:00"}`, "first", "second")
		tb.expect(t, `{"field":"createdAt","operator":"gt","value":"9999-12-31T23:00:00-02:00"}`)
	})
	t.Run("converts a duration on lt for the older-than case", func(t *testing.T) {
		tb.expect(t, `{"field":"updatedAt","operator":"lt","value":"-P30D"}`, "percent", "digits")
	})
	t.Run("converts a duration on gt for the further-than-future case", func(t *testing.T) {
		tb.expect(t, `{"field":"dueDate","operator":"gt","value":"P1M"}`, "percent")
	})
	t.Run("does not transform a duration-shaped value on eq", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"eq","value":"P1D"}`, "duration")

		// A date field takes no duration on eq.
		rejects(t, schema, `[{"field":"updatedAt","operator":"eq","value":"P1D"}]`)
	})
	t.Run("does not transform a duration-shaped value on neq", func(t *testing.T) {
		got := tb.match(t, `{"field":"title","operator":"neq","value":"P1D"}`)
		if slices.Contains(got, "duration") || !slices.Contains(got, "first") {
			t.Errorf("neq P1D matched %v", got)
		}
	})
	t.Run("does not transform duration-shaped values inside an in array", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"in","value":["P1D"]}`, "duration")
		rejects(t, schema, `[{"field":"updatedAt","operator":"in","value":["-P1D"]}]`)
	})
	t.Run("does not transform duration-shaped values on non-date fields", func(t *testing.T) {
		// Compared as text: "P1D" sorts after the titles that start with
		// a capital letter before P.
		got := tb.match(t, `{"field":"title","operator":"gte","value":"P1D"}`)
		if !slices.Contains(got, "duration") || !slices.Contains(got, "end") || slices.Contains(got, "first") {
			t.Errorf("title gte P1D matched %v", got)
		}
	})
	t.Run("passes through ISO 8601 datetimes unchanged on gte", func(t *testing.T) {
		tb.expect(t, `{"field":"createdAt","operator":"gte","value":"2024-01-01"}`, "second")
		tb.expect(t, `{"field":"createdAt","operator":"gte","value":"2023-01-01T00:00:00Z"}`, "first", "second")
	})
	t.Run("passes through numeric values unchanged on gte", func(t *testing.T) {
		// Dates are not numbers in Go; numeric fields compare as numbers.
		tb.expect(t, `{"field":"count","operator":"gte","value":10}`, append(others, "percent")...)
		rejects(t, schema, `[{"field":"createdAt","operator":"gte","value":1700000000}]`)
	})
	t.Run("converts a flat AND group at the root", func(t *testing.T) {
		tb.expect(t, `{"operator":"AND","filters":[{"field":"title","operator":"contains","value":"document"},{"field":"templateId","operator":"isNull"}]}`, "first")
	})
	t.Run("converts isNull and isNotNull", func(t *testing.T) {
		tb.expect(t, `{"field":"templateId","operator":"isNotNull"}`, "second", "percent")
		got := tb.match(t, `{"field":"publishedAt","operator":"isNull"}`)
		if !slices.Equal(got, []string{"empty", "first", "percent", "second"}) {
			t.Errorf("publishedAt isNull matched %v", got)
		}
	})
	t.Run("converts an OR group recursively", func(t *testing.T) {
		tb.expect(t, `{"operator":"OR","filters":[{"field":"title","operator":"eq","value":"5050"},{"field":"title","operator":"eq","value":"axb"}]}`, "digits", "letter")
	})
	t.Run("converts nested AND-of-OR", func(t *testing.T) {
		tb.expect(t, `{"operator":"AND","filters":[
			{"field":"title","operator":"contains","value":"o"},
			{"operator":"OR","filters":[{"field":"templateId","operator":"isNull"},{"field":"templateId","operator":"eq","value":"t1"}]}
		]}`, "first", "second")
	})
	t.Run("rejects userId with a non-eq/in operator", func(t *testing.T) {
		s := filter.Schema{"userId": {Kind: filter.UUID, Operators: []string{"eq", "in"}}}
		rejects(t, s, `[{"field":"userId","operator":"neq","value":"6f2e8f0c-4a8b-4d3e-9c1a-2b7d5e9f1a3c"}]`)
	})

	// "maps userId eq/in to collaboratorIds" and "rejects ownerIds without a
	// teamId" are the documents schema's Match functions, tested through
	// documents.list in internal/documents; the schema always has the team.
}

func TestBuildWhereLikeEscaping(t *testing.T) {
	tb := newTable(t)
	t.Run("must escape backslashes in contains values", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"contains","value":"\\"}`, "backslash")
	})
	t.Run("must escape underscores so they cannot match arbitrary chars", func(t *testing.T) {
		tb.expect(t, `{"field":"title","operator":"startsWith","value":"a_b"}`, "underscore")
		tb.expect(t, `{"field":"title","operator":"contains","value":"%"}`, "percent")
	})
}

func TestDateFromDuration(t *testing.T) {
	now := time.Date(2024, 3, 31, 12, 0, 0, 0, time.UTC)
	t.Run("returns a now()+interval literal for a positive duration", func(t *testing.T) {
		if got := filter.FromDuration(now, "P1D"); !got.Equal(now.AddDate(0, 0, 1)) {
			t.Errorf("P1D = %v", got)
		}
	})
	t.Run("preserves a multi-unit positive duration verbatim", func(t *testing.T) {
		want := now.AddDate(1, 2, 3).Add(4*time.Hour + 5*time.Minute + 6*time.Second)
		if got := filter.FromDuration(now, "P1Y2M3DT4H5M6S"); !got.Equal(want) {
			t.Errorf("P1Y2M3DT4H5M6S = %v, want %v", got, want)
		}
	})
	t.Run("returns a now()-interval literal for a negative duration", func(t *testing.T) {
		if got := filter.FromDuration(now, "-P7D"); !got.Equal(now.AddDate(0, 0, -7)) {
			t.Errorf("-P7D = %v", got)
		}
	})
	t.Run("strips the sign from the magnitude in negative durations", func(t *testing.T) {
		if got := filter.FromDuration(now, "-PT1H"); !got.Equal(now.Add(-time.Hour)) {
			t.Errorf("-PT1H = %v", got)
		}
	})
	t.Run("throws on invalid input", func(t *testing.T) {
		for _, s := range []string{"", "P", "P1.5D", "P1D'", "P-1D", "p1d"} {
			if filter.IsDuration(s) {
				t.Errorf("%q is a duration", s)
			}
		}
	})

	// dateFromDuration SQL safety: Go binds the computed date as a
	// parameter, and only values IsDuration accepts are read as durations.
	t.Run("must throw on inputs containing SQL quote characters", func(t *testing.T) {
		if filter.IsDuration("P1D' OR 1=1 --") {
			t.Error("accepted a quote")
		}
	})
	t.Run("must throw on inputs containing whitespace", func(t *testing.T) {
		if filter.IsDuration("P 1D") {
			t.Error("accepted whitespace")
		}
	})
	t.Run("must throw on inputs with disallowed characters", func(t *testing.T) {
		for _, s := range []string{"P1D;DROP", "P1D-", "P1D--", "P1D/*", "P1D)", "1D", "PT", "P", "", "P1.5D"} {
			if filter.IsDuration(s) {
				t.Errorf("%q is a duration", s)
			}
		}
	})
	t.Run("rejects a malformed duration on a date field", func(t *testing.T) {
		rejects(t, schema, `[{"field":"updatedAt","operator":"gte","value":"P1D' OR 1=1 --"}]`)
	})
}

// ids is a schema of plain string fields for the tree helpers, whose Node
// cases use short ids.
var ids = filter.Schema{
	"title":            {Kind: filter.String},
	"archivedAt":       {Kind: filter.Date},
	"createdAt":        {Kind: filter.Date},
	"collectionId":     {Kind: filter.String},
	"parentDocumentId": {Kind: filter.String},
}

func tree(t *testing.T, s string) *filter.Node {
	t.Helper()
	nodes, err := filter.Parse(json.RawMessage("["+s+"]"), ids)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return &nodes[0]
}

func TestHasFieldInFilter(t *testing.T) {
	t.Run("finds a leaf field at the root", func(t *testing.T) {
		if !filter.HasField(tree(t, `{"field":"archivedAt","operator":"isNotNull"}`), "archivedAt") {
			t.Error("not found")
		}
	})
	t.Run("returns false for a non-matching leaf at the root", func(t *testing.T) {
		if filter.HasField(tree(t, `{"field":"title","operator":"eq","value":"x"}`), "archivedAt") {
			t.Error("found")
		}
	})
	t.Run("finds a field inside a nested group", func(t *testing.T) {
		n := tree(t, `{"operator":"OR","filters":[{"field":"title","operator":"eq","value":"x"},{"operator":"AND","filters":[{"field":"archivedAt","operator":"isNotNull"}]}]}`)
		if !filter.HasField(n, "archivedAt") || filter.HasField(n, "createdAt") {
			t.Error("wrong result")
		}
	})
	t.Run("walks recursively across both AND and OR groups", func(t *testing.T) {
		n := tree(t, `{"operator":"AND","filters":[{"operator":"OR","filters":[{"field":"archivedAt","operator":"isNotNull"},{"field":"title","operator":"contains","value":"x"}]}]}`)
		if !filter.HasField(n, "archivedAt") {
			t.Error("not found")
		}
	})
}

func TestCollectEqValues(t *testing.T) {
	values := func(t *testing.T, s string) []string {
		got := filter.Values(tree(t, s), "collectionId")
		slices.Sort(got)
		return got
	}
	t.Run("collects eq and in values across the tree", func(t *testing.T) {
		got := values(t, `{"operator":"OR","filters":[
			{"field":"collectionId","operator":"eq","value":"a"},
			{"field":"collectionId","operator":"in","value":["b","c"]},
			{"field":"collectionId","operator":"neq","value":"d"}]}`)
		if !slices.Equal(got, []string{"a", "b", "c"}) {
			t.Errorf("got %v", got)
		}
	})
	t.Run("collectEqValues returns an empty list when the field is absent", func(t *testing.T) {
		if got := values(t, `{"field":"title","operator":"eq","value":"x"}`); len(got) != 0 {
			t.Errorf("got %v", got)
		}
	})
	t.Run("collectEqValues ignores non-eq/in operators", func(t *testing.T) {
		got := values(t, `{"operator":"AND","filters":[
			{"field":"collectionId","operator":"neq","value":"a"},
			{"field":"collectionId","operator":"isNull"},
			{"field":"collectionId","operator":"notIn","value":["b"]}]}`)
		if len(got) != 0 {
			t.Errorf("got %v", got)
		}
	})
	t.Run("collectEqValues finds matches across deeply nested groups", func(t *testing.T) {
		got := values(t, `{"operator":"AND","filters":[{"operator":"OR","filters":[
			{"field":"collectionId","operator":"eq","value":"a"},
			{"operator":"AND","filters":[{"field":"collectionId","operator":"in","value":["b"]}]}]}]}`)
		if !slices.Equal(got, []string{"a", "b"}) {
			t.Errorf("got %v", got)
		}
	})
	t.Run("must NOT authorize values that are smuggled through non-eq/in operators today", func(t *testing.T) {
		for _, leaf := range []string{
			`{"field":"collectionId","operator":"neq","value":"x"}`,
			`{"field":"collectionId","operator":"contains","value":"x"}`,
			`{"field":"collectionId","operator":"startsWith","value":"x"}`,
			`{"field":"collectionId","operator":"endsWith","value":"x"}`,
			`{"field":"collectionId","operator":"notIn","value":["x"]}`,
			`{"field":"collectionId","operator":"isNull"}`,
			`{"field":"collectionId","operator":"isNotNull"}`,
		} {
			if got := values(t, leaf); len(got) != 0 {
				t.Errorf("%s collected %v", leaf, got)
			}
		}
	})
}

func TestExtractTopLevelEqValue(t *testing.T) {
	for _, c := range []struct {
		name, filter, want string
	}{
		{"returns the value for a leaf at the root",
			`{"field":"parentDocumentId","operator":"eq","value":"p1"}`, "p1"},
		{"returns the value when wrapped in a single AND group",
			`{"operator":"AND","filters":[{"field":"title","operator":"eq","value":"x"},{"field":"parentDocumentId","operator":"eq","value":"p1"}]}`, "p1"},
		{"returns undefined inside an OR group",
			`{"operator":"OR","filters":[{"field":"parentDocumentId","operator":"eq","value":"p1"},{"field":"parentDocumentId","operator":"eq","value":"p2"}]}`, ""},
		{"returns undefined when multiple eq leaves exist",
			`{"operator":"AND","filters":[{"field":"parentDocumentId","operator":"eq","value":"p1"},{"field":"parentDocumentId","operator":"eq","value":"p2"}]}`, ""},
		{"returns undefined for a non-matching leaf at the root",
			`{"field":"title","operator":"eq","value":"x"}`, ""},
		{"returns undefined when the matching leaf uses a non-eq operator",
			`{"field":"parentDocumentId","operator":"isNull"}`, ""},
		{"returns undefined when the matching AND leaf uses a non-eq operator",
			`{"operator":"AND","filters":[{"field":"title","operator":"eq","value":"x"},{"field":"parentDocumentId","operator":"isNull"}]}`, ""},
		{"returns undefined when an AND group has no matching leaves",
			`{"operator":"AND","filters":[{"field":"title","operator":"eq","value":"x"}]}`, ""},
		{"does not recurse into nested groups within AND",
			`{"operator":"AND","filters":[{"operator":"AND","filters":[{"field":"parentDocumentId","operator":"eq","value":"p1"}]}]}`, ""},
		{"must NOT extract a parentDocumentId nested inside an OR group",
			`{"operator":"OR","filters":[{"field":"parentDocumentId","operator":"eq","value":"p1"},{"field":"title","operator":"contains","value":"x"}]}`, ""},
		{"must NOT extract a parentDocumentId from a nested AND inside the root AND",
			`{"operator":"AND","filters":[{"field":"title","operator":"contains","value":"x"},{"operator":"AND","filters":[{"field":"parentDocumentId","operator":"eq","value":"p1"}]}]}`, ""},
		{"must extract a parentDocumentId at the root or in a one-leaf top-level AND",
			`{"operator":"AND","filters":[{"field":"title","operator":"contains","value":"x"},{"field":"parentDocumentId","operator":"eq","value":"p1"}]}`, "p1"},
		{"must NOT extract a parentDocumentId when more than one leaf references the field",
			`{"operator":"AND","filters":[{"field":"parentDocumentId","operator":"eq","value":"p1"},{"field":"parentDocumentId","operator":"eq","value":"p2"}]}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := filter.TopLevelEq(tree(t, c.filter), "parentDocumentId"); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// mapFilterFields has no Go function: a schema field's Column names the
// column it compares, which leaves the request's filter tree unchanged.
func TestMapFilterFields(t *testing.T) {
	s := filter.Schema{
		"userId": {Kind: filter.String, Column: "createdById"},
		"title":  {Kind: filter.String},
	}
	db := openDB(t,
		"CREATE TABLE docs (id TEXT, title TEXT, createdById TEXT)",
		"INSERT INTO docs VALUES ('a', 'x', 'u1'), ('b', 'x', 'u2')")
	raw := `[{"operator":"OR","filters":[{"operator":"AND","filters":[{"field":"userId","operator":"eq","value":"u1"},{"field":"title","operator":"eq","value":"x"}]}]}]`
	nodes, err := filter.Parse(json.RawMessage(raw), s)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("renames fields inside nested groups", func(t *testing.T) {
		var got []string
		if err := db.Select("id").From("docs").Where(where(t, filter.Combine(nodes), s)).Column(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, []string{"a"}) {
			t.Errorf("got %v", got)
		}
	})
	t.Run("does not mutate the input filter tree", func(t *testing.T) {
		if !filter.HasField(filter.Combine(nodes), "userId") || filter.HasField(filter.Combine(nodes), "createdById") {
			t.Error("the tree was renamed")
		}
	})
}

func TestFilterValidation(t *testing.T) {
	t.Run("should reject an unknown field", func(t *testing.T) {
		rejects(t, schema, `[{"field":"nope","operator":"eq","value":"x"}]`)
	})
	t.Run("should reject a value provided with isNull", func(t *testing.T) {
		rejects(t, schema, `[{"field":"publishedAt","operator":"isNull","value":"x"}]`)
	})
	t.Run("should reject a scalar value for the in operator", func(t *testing.T) {
		rejects(t, schema, `[{"field":"title","operator":"in","value":"x"}]`)
	})
	t.Run("must reject filters when in[] is empty", func(t *testing.T) {
		rejects(t, schema, `[{"field":"title","operator":"in","value":[]}]`)
	})
	t.Run("must reject filters when an empty array is passed", func(t *testing.T) {
		rejects(t, schema, `[]`)
	})
	t.Run("must reject NOT-style operators that are not in the comparison allowlist", func(t *testing.T) {
		for _, op := range []string{"not", "ne", "notLike", "notILike", "like", "iLike", "regexp", "between"} {
			rejects(t, schema, `[{"field":"title","operator":"`+op+`","value":"x"}]`)
		}
		rejects(t, schema, `[{"operator":"NOT","filters":[{"field":"title","operator":"eq","value":"x"}]}]`)
	})
	t.Run("must not allow exceeding maxInValues limit on in[]", func(t *testing.T) {
		values := make([]string, 101)
		for i := range values {
			values[i] = `"x"`
		}
		rejects(t, schema, `[{"field":"title","operator":"in","value":[`+strings.Join(values, ",")+`]}]`)
	})
	t.Run("should reject filter nesting beyond the depth limit", func(t *testing.T) {
		nested := `{"field":"title","operator":"eq","value":"x"}`
		for range 6 {
			nested = `{"operator":"AND","filters":[` + nested + `]}`
		}
		rejects(t, schema, `[`+nested+`]`)
	})
	t.Run("rejects dates that do not exist, as z.iso.date() does", func(t *testing.T) {
		for _, v := range []string{"2024-02-30", "2023-02-29", "2024-13-01", "2024-01-01T24:00:00Z", "2024-01-01T12:60Z"} {
			rejects(t, schema, `[{"field":"createdAt","operator":"gte","value":"`+v+`"}]`)
			rejects(t, schema, `[{"field":"createdAt","operator":"in","value":["`+v+`"]}]`)
		}
		parse(t, `{"field":"createdAt","operator":"gte","value":"2024-02-29"}`)
	})
}

func TestDurationRange(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for s, want := range map[string]bool{
		"-P1Y": true, "P7D": true, "-PT36H": true, "P1000Y": true,

		// Postgres takes these, so they compare as Outline does. An
		// interval's time is microseconds in 64 bits, about 292,000 years.
		"-P2026Y": true, "P8000Y": true, "-PT500000000S": true, "-PT150000000M": true,
		"PT5000000000000S": true, "P78000000D": true,

		// Postgres refuses these.
		"-P999999999Y": false, "P999999999Y": false, "-PT99999999999999999S": false,
		"P300000Y": false, "-P7000Y": false, "P3000000000M": false, "P2147483647D": false,
		"PT9300000000000S": false, "P2147483648D": false, "P1000000000000001Y": false,
	} {
		if got := filter.InRange(now, s); got != want {
			t.Errorf("InRange(%q) = %v, want %v", s, got, want)
		}
	}
	if got := filter.FromDuration(now, "-PT36H"); !got.Equal(now.Add(-36 * time.Hour)) {
		t.Errorf("-PT36H = %v", got)
	}
	t.Run("accepts timestamps from 4714-11-24 BC", func(t *testing.T) {
		now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		if !filter.InRange(now, "-P6739Y") {
			t.Error("refused 4714-12-03 BC")
		}
		if filter.InRange(now, "-P6739Y10D") || filter.InRange(now, "-P6740Y") {
			t.Error("accepted a date before 4714-11-24 BC")
		}
	})
	t.Run("adds months as Postgres does, keeping to the end of shorter months", func(t *testing.T) {
		for _, c := range []struct {
			from     time.Time
			duration string
			want     time.Time
		}{
			{time.Date(2024, 3, 31, 9, 0, 0, 0, time.UTC), "-P1M", time.Date(2024, 2, 29, 9, 0, 0, 0, time.UTC)},
			{time.Date(2024, 5, 31, 9, 0, 0, 0, time.UTC), "P1M", time.Date(2024, 6, 30, 9, 0, 0, 0, time.UTC)},
			{time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC), "P1Y", time.Date(2025, 2, 28, 0, 0, 0, 0, time.UTC)},
			{time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC), "P1Y1M", time.Date(2025, 3, 29, 0, 0, 0, 0, time.UTC)},
			{time.Date(2024, 1, 31, 0, 0, 0, 0, time.UTC), "P1M1D", time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)},
			{time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), "-P13M", time.Date(2022, 12, 15, 0, 0, 0, 0, time.UTC)},
		} {
			if got := filter.FromDuration(c.from, c.duration); !got.Equal(c.want) {
				t.Errorf("%v %s = %v, want %v", c.from, c.duration, got, c.want)
			}
		}
	})
	t.Run("adds hours as elapsed time across a daylight saving change", func(t *testing.T) {
		ny, err := time.LoadLocation("America/New_York")
		if err != nil {
			t.Skip(err)
		}
		from := time.Date(2024, 3, 9, 12, 0, 0, 0, ny)
		if got := filter.FromDuration(from, "PT36H"); got.Sub(from) != 36*time.Hour {
			t.Errorf("PT36H moved %v", got.Sub(from))
		}
	})
	t.Run("must reject an out-of-range duration rather than fail at the database", func(t *testing.T) {
		for _, v := range []string{"-P999999999Y", "P999999999Y", "-PT99999999999999999S"} {
			outOfRange(t, `[{"field":"createdAt","operator":"gte","value":"`+v+`"}]`)
		}
	})
	t.Run("rejects absolute dates before year 1 in UTC, which Postgres has not", func(t *testing.T) {
		for _, v := range []string{"0000-01-01", "0000-06-01T00:00:00Z", "0001-01-01T00:30:00+01:00"} {
			outOfRange(t, `[{"field":"createdAt","operator":"gte","value":"`+v+`"}]`)
			outOfRange(t, `[{"field":"createdAt","operator":"in","value":["2024-01-01","`+v+`"]}]`)
		}
		where(t, parse(t, `{"field":"createdAt","operator":"gte","value":"0001-01-01"}`), schema)
	})
	t.Run("checks the dates of a field that builds its own condition", func(t *testing.T) {
		s := filter.Schema{"createdAt": {Kind: filter.Date, Operators: []string{"eq", "in"}, Match: func([]string) dbx.Expression {
			return dbx.NewExp("1 = 1")
		}}}
		nodes, err := filter.Parse(json.RawMessage(`[{"field":"createdAt","operator":"in","value":["2024-01-01","0000-01-01"]}]`), s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := filter.Where(filter.Combine(nodes), s); err == nil {
			t.Error("accepted a date before year 1")
		}
	})
}

// where is filter.Where for filters that must be in range.
func where(t *testing.T, n *filter.Node, s filter.Schema) dbx.Expression {
	t.Helper()
	exp, err := filter.Where(n, s)
	if err != nil {
		t.Fatal(err)
	}
	return exp
}

// outOfRange checks that Parse accepts filters and Where refuses them with
// Postgres's out of range error.
func outOfRange(t *testing.T, filters string) {
	t.Helper()
	if _, err := filter.Where(parse(t, filters), schema); err == nil || !strings.Contains(err.Error(), "Date value in request is out of range") {
		t.Errorf("%s: got error %v", filters, err)
	}
}
