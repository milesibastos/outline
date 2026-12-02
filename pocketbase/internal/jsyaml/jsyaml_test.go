package jsyaml

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// dump_test.json holds js-yaml 4.3.2's output of
// yaml.dump({ key: s, nested: { value: s } }, { lineWidth: -1 }) for each
// string s, generated with Node.
func TestDumpMatchesJSYAML(t *testing.T) {
	raw, err := os.ReadFile("dump_test.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases [][2]string
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		got := Dump(Mapping{{"key", c[0]}, {"nested", Mapping{{"value", c[0]}}}})
		if got != c[1] {
			t.Errorf("Dump(%q) =\n%s\nwant\n%s", c[0], got, c[1])
		}
	}
}

// js-yaml only reads a number back when it is finite as a double
// (isFinite in resolveYamlInteger and resolveYamlFloat), so larger ones are
// written plain.
func TestDumpNumbersTooLargeForADouble(t *testing.T) {
	for s, want := range map[string]string{
		"1e400":                         "1e400",
		"+1e309":                        "+1e309",
		strings.Repeat("9", 400):        strings.Repeat("9", 400),
		"0x" + strings.Repeat("F", 300): "0x" + strings.Repeat("F", 300),
		"1e308":                         "'1e308'",
		"1e-400":                        "'1e-400'",
		strings.Repeat("9", 300):        "'" + strings.Repeat("9", 300) + "'",
		".inf":                          "'.inf'",
	} {
		if got := Dump(Mapping{{"key", s}}); got != "key: "+want+"\n" {
			t.Errorf("Dump(%q) = %q, want %q", s, got, "key: "+want+"\n")
		}
	}
}
