package documents

import (
	"strings"
	"testing"
)

func TestFTSQuery(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"hello world", `"hello" AND "world"*`},
		{`"hello world"`, `"hello world"`},
		{`"exact phrase" more`, `"exact phrase" AND "more"*`},
		{"foo-bar", `"foo-bar"*`},
		{"cats or dogs", `"cats" OR "dogs"*`},
		{"-draft notes", `"notes"* NOT "draft"`},
		{"notes -draft", `"notes" NOT "draft"`},
		{`say "hi`, `"say" AND "hi"*`},
		{"!!! ...", ""},
		{"", ""},
	} {
		if got := ftsQuery(c.in); got != c.want {
			t.Errorf("ftsQuery(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestParseQuery(t *testing.T) {
	q := parseQuery(`"exact phrase" see https://example.com/a?b=c`)
	if !q.fullText || len(q.contains) != 2 || q.contains[0] != "exact phrase" || q.contains[1] != "https://example.com/a?b=c" {
		t.Fatalf("unexpected %+v", q)
	}
	if q := parseQuery(`"only quoted"`); q.fullText || len(q.contains) != 1 {
		t.Fatalf("a quoted query matches as literal text only: %+v", q)
	}
	if q := parseQuery("plain words"); !q.fullText || len(q.contains) != 0 {
		t.Fatalf("unexpected %+v", q)
	}

	// URLs are found before the rest is cut to maxQueryLength.
	long := `"` + strings.Repeat("w", maxQueryLength-2) + `" https://example.com/x`
	if q := parseQuery(long); len(q.contains) != 2 || q.contains[1] != "https://example.com/x" || q.fullText {
		t.Fatalf("expected the URL kept in a long query: %+v", q.urls)
	}
}

func TestSearchContext(t *testing.T) {
	text := "Intro. The quick brown fox jumps over the lazy dog."
	if got := newContextMatcher("quick fox").snippet(text); got != "Intro. The <b>quick</b> brown <b>fox</b> jumps over the lazy dog" {
		t.Fatalf("unexpected context %q", got)
	}
	if got := newContextMatcher("the dog").snippet(text); got != "Intro. The quick brown fox jumps over the lazy <b>dog</b>" {
		t.Fatalf("expected stop words not highlighted: %q", got)
	}
	if got := newContextMatcher(`fox "" " "`).snippet(text); got != "Intro. The quick brown fox jumps over the lazy dog" {
		t.Fatalf("expected empty phrases not highlighted: %q", got)
	}
}
