package mcp

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/documents"
)

// The success and optionalString cases port server/mcp/util.test.ts.

func TestSuccess(t *testing.T) {
	if got := SuccessList([]any{}); !reflect.DeepEqual(got.Content, []Content{Text("[]")}) {
		t.Fatalf("empty list: %v", got)
	}
	got := SuccessList([]map[string]string{{"id": "a"}, {"id": "b"}})
	if !reflect.DeepEqual(got.Content, []Content{Text(`{"id":"a"}`), Text(`{"id":"b"}`)}) {
		t.Fatalf("list: %v", got)
	}
	if got := Success(map[string]bool{"success": true}); !reflect.DeepEqual(got.Content, []Content{Text(`{"success":true}`)}) {
		t.Fatalf("object: %v", got)
	}
	if got := Success(map[string]string{"text": "<a & b>"}); got.Content[0].Text != `{"text":"<a & b>"}` {
		t.Fatalf("HTML was escaped: %v", got)
	}
}

func TestOptionalString(t *testing.T) {
	s := Schema{{Name: "query", Kind: String, Optional: true, EmptyAsMissing: true}}
	for in, want := range map[string]Args{
		"omitted":    {},
		"":           {},
		"hello":      {"query": "hello"},
		"whitespace": {"query": "  "},
	} {
		args := map[string]any{"query": in}
		switch in {
		case "omitted":
			args = map[string]any{}
		case "whitespace":
			args = map[string]any{"query": "  "}
		}
		got, err := s.Parse(args)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: got %v, %v", in, got, err)
		}
	}
}

func TestSchemaParse(t *testing.T) {
	s := Schema{
		{Name: "id", Kind: String},
		{Name: "offset", Kind: Integer, Coerce: true, Default: 0, Min: Int(0)},
		{Name: "limit", Kind: Integer, Coerce: true, Optional: true, Min: Int(1), Max: Int(100)},
		{Name: "archive", Kind: Boolean, Optional: true},
		{Name: "icon", Kind: String, Optional: true, Nullable: true},
		{Name: "ownerIds", Kind: StringArray, Optional: true, Format: "uuid", MaxLength: 2},
		{Name: "reason", Kind: String, Optional: true, Nullable: true, Trim: true, MaxLength: 3},
	}
	got, err := s.Parse(map[string]any{"id": "x", "limit": "5", "icon": nil, "reason": "  ab  ", "unknown": 1})
	if err != nil {
		t.Fatal(err)
	}
	want := Args{"id": "x", "offset": 0, "limit": 5, "icon": nil, "reason": "ab"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if !got.Has("icon") || got.OptionalString("icon") != nil || got.Has("archive") {
		t.Fatalf("null and missing fields: %v", got)
	}

	for args, want := range map[*map[string]any]string{
		{}:                                  "id: Invalid input: expected string, received undefined",
		{"id": 1}:                           "id: Invalid input: expected string, received number",
		{"id": "x", "limit": 0}:             "limit: Too small: expected number to be >=1",
		{"id": "x", "limit": 1.5}:           "limit: Invalid input: expected int, received number",
		{"id": "x", "limit": "abc"}:         "limit: Invalid input: expected number, received NaN",
		{"id": "x", "archive": "yes"}:       "archive: Invalid input: expected boolean, received string",
		{"id": "x", "ownerIds": []any{"a"}}: "ownerIds.0: Invalid UUID",
		{"id": "x", "limit": "inf"}:         "limit: Invalid input: expected number, received NaN",
		{"id": "x", "limit": "infinity"}:    "limit: Invalid input: expected number, received NaN",

		// z.uuid() wants a version from 1 to 8 and the RFC variant.
		{"id": "x", "ownerIds": []any{"00000000-0000-0000-0000-000000000001"}}: "ownerIds.0: Invalid UUID",
		{"id": "x", "ownerIds": []any{"9b2f1c7e-3a4d-4e5f-c123-456789abcdef"}}: "ownerIds.0: Invalid UUID",
		{"id": "x", "ownerIds": []any{1, 2, 3}}:                                "ownerIds: Too big: expected array to have <=2 items",
		{"id": "x", "reason": "abcd"}:                                          "reason: Too big: expected string to have <=3 characters",
		{"limit": 200}:                                                         "id: Invalid input: expected string, received undefined, limit: Too big: expected number to be <=100",
	} {
		if _, err := s.Parse(*args); err == nil || err.Error() != want {
			t.Fatalf("%v: got %v, want %q", *args, err, want)
		}
	}

	got, err = s.Parse(map[string]any{"id": "x", "ownerIds": []any{"9b2f1c7e-3a4d-4e5f-8123-456789abcdef", "00000000-0000-0000-0000-000000000000"}})
	if err != nil || len(got.Strings("ownerIds")) != 2 {
		t.Fatalf("valid UUIDs: %v, %v", got, err)
	}
}

func TestParseMessage(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`:             true,
		`{"jsonrpc":"2.0","id":"a","method":"ping"}`:           true,
		`{"jsonrpc":"2.0","method":"notifications/x"}`:         true,
		`{"jsonrpc":"2.0","id":1,"result":{}}`:                 true,
		`{"jsonrpc":"2.0","id":1.5,"method":"ping"}`:           false,
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`:          false,
		`{"jsonrpc":"2.0","id":1,"method":null}`:               false,
		`{"JSONRPC":"2.0","id":1,"method":"ping"}`:             false,
		`{"jsonrpc":"2.0","ID":1,"Method":"ping"}`:             false,
		`{"jsonrpc":"2.0","id":1,"method":"ping","params":[]}`: false,
	} {
		if _, ok := parseMessage([]byte(raw)); ok != want {
			t.Fatalf("%s: got %v, want %v", raw, ok, want)
		}
	}

	// Members only match their exact names, so "ID" is not an id and the
	// message is a notification.
	m, ok := parseMessage([]byte(`{"jsonrpc":"2.0","method":"ping","ID":1}`))
	if !ok || m.isRequest() {
		t.Fatalf("ID was read as id: %+v", m)
	}
}

func TestStampNilResult(t *testing.T) {
	s := &Server{Info: Implementation{Name: "outline", Version: "1"}}
	out, _ := s.stamp("tools/call", (*Result)(nil)).(map[string]any)
	if out["resultType"] != "complete" {
		t.Fatalf("stamp: %v", out)
	}
}

func TestJSONSchema(t *testing.T) {
	s := Schema{
		{Name: "id", Kind: String, Description: "The id."},
		{Name: "offset", Kind: Integer, Default: 0, Min: Int(0)},
		{Name: "icon", Kind: String, Optional: true, Nullable: true},
	}
	got := s.JSONSchema()
	want := map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object",
		"properties": map[string]any{
			"id":     map[string]any{"type": "string", "description": "The id."},
			"offset": map[string]any{"type": "integer", "minimum": 0, "default": 0},
			"icon":   map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
		},
		"required": []string{"id"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// nodeRoot is the repository root, where the Node server lives.
const nodeRoot = "../../.."

// TestSkillsMatchNode keeps skills/ a copy of server/mcp/skills.
func TestSkillsMatchNode(t *testing.T) {
	nodeSkills, err := readSkills(os.DirFS(filepath.Join(nodeRoot, "server/mcp")), "skills")
	if err != nil {
		t.Skipf("no Node skills: %v", err)
	}
	ours, err := skills()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ours, nodeSkills) {
		t.Fatal("internal/mcp/skills differs from server/mcp/skills: copy the Node skills again")
	}
}

// TestIconNames keeps IconNames in sync with shared/utils/IconNames.ts.
func TestIconNames(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(nodeRoot, "shared/utils/IconNames.ts"))
	if err != nil {
		t.Skipf("no IconNames.ts: %v", err)
	}
	var names []string
	for _, m := range regexp.MustCompile(`(?m)^\s+"([^"]+)",$`).FindAllStringSubmatch(string(src), -1) {
		names = append(names, m[1])
	}
	if !reflect.DeepEqual(names, IconNames) {
		t.Fatal("IconNames differs from shared/utils/IconNames.ts")
	}
}

// TestBreadcrumb ports the buildBreadcrumb cases of server/mcp/util.test.ts.
func TestBreadcrumb(t *testing.T) {
	node := func(id, title string, children ...documents.Node) documents.Node {
		return documents.Node{ID: id, Title: title, Children: children}
	}
	structure := []documents.Node{
		node("a", "Onboarding", node("b", "Setup guide", node("c", "Database")), node("d", "Glossary")),
		node("e", "Architecture"),
	}
	for _, tc := range []struct {
		id    string
		nodes []documents.Node
		want  string
	}{
		{"a", structure, "Engineering"},
		{"e", structure, "Engineering"},
		{"b", structure, "Engineering › Onboarding"},
		{"c", structure, "Engineering › Onboarding › Setup guide"},
		{"d", structure, "Engineering › Onboarding"},
		{"missing", structure, "Engineering"},
		{"a", nil, "Engineering"},
		{"a", []documents.Node{}, "Engineering"},
	} {
		if got := (&crumbs{"Engineering", breadcrumbMap(tc.nodes, "Engineering")}).of(tc.id); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.id, got, tc.want)
		}
	}
}

func TestPaginateText(t *testing.T) {
	for _, tc := range []struct {
		text          string
		offset, limit int
		want          textPage
	}{
		{"short", 0, 100, textPage{text: "short"}},
		{"one\ntwo\nthree", 0, 9, textPage{text: "one\ntwo\n", nextOffset: 8, textLength: 13}},
		{"aaaa", 0, 2, textPage{text: "aa", nextOffset: 2, textLength: 4}},
		{"ab😀c", 2, 1, textPage{text: "😀", nextOffset: 4, textLength: 5}},
		{"abc", 10, 5, textPage{}},
	} {
		if got := paginateText(tc.text, tc.offset, tc.limit); got != tc.want {
			t.Errorf("%q from %d: got %+v, want %+v", tc.text, tc.offset, got, tc.want)
		}
	}
}

func TestTruncateUTF16(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
		cut  bool
	}{
		{"abc", 3, "abc", false},
		{"abcd", 3, "abc", true},
		{"ééé", 3, "ééé", false},
		{"éééé", 3, "ééé", true},
		{"a😀b", 3, "a😀", true},
		{"a😀b", 2, "a", true},
	} {
		if got, cut := truncateUTF16(tc.in, tc.n); got != tc.want || cut != tc.cut {
			t.Errorf("truncateUTF16(%q, %d) = %q, %v", tc.in, tc.n, got, cut)
		}
	}
}
