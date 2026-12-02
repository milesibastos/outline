package jsyaml

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/dump.json holds js-yaml 4.3.2's output of
// yaml.dump({ key: s, nested: { value: s } }, { lineWidth: -1 }) for each
// string s, generated with Node.
func TestDumpMatchesJSYAML(t *testing.T) {
	raw, err := os.ReadFile("testdata/dump.json")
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
