package revisions

import "testing"

func TestContentEqual(t *testing.T) {
	plain := `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hello world"}]}]}`

	// A comment on "world" splits the text node in two.
	split := `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hello "},{"type":"text","text":"world","marks":[{"type":"comment","attrs":{"id":"c1"}}]}]}]}`
	bold := `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hello "},{"type":"text","text":"world","marks":[{"type":"strong"},{"type":"comment","attrs":{"id":"c1"}}]}]}]}`
	changed := `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hello there "},{"type":"text","text":"world","marks":[{"type":"comment","attrs":{"id":"c1"}}]}]}]}`
	for _, tc := range []struct {
		a, b   string
		ignore []string
		want   bool
	}{
		{plain, plain, nil, true},
		{plain, split, nil, false},
		{plain, split, []string{"comment"}, true},
		{plain, bold, []string{"comment"}, false},
		{plain, changed, []string{"comment"}, false},
	} {
		got, err := contentEqual([]byte(tc.a), []byte(tc.b), tc.ignore...)
		if err != nil || got != tc.want {
			t.Errorf("contentEqual(%s, %s, %v) = %v, %v; want %v", tc.a, tc.b, tc.ignore, got, err, tc.want)
		}
	}
}
