package documents

import (
	"strings"
	"testing"
)

func TestFTSQuery(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"hello world", `"hello" AND "world"*`},
		{`"hello world"`, `"hello world"`},
		{`"exact phrase" words`, `"exact phrase" AND "words"*`},
		{"foo-bar", `"foo-bar"*`},
		{"cats or dogs", `"cats" OR "dogs"*`},
		{"-draft notes", `"notes"* NOT "draft"`},
		{"notes -draft", `"notes" NOT "draft"`},
		{`say "hi`, `"say" AND "hi"*`},
		{"!!! ...", ""},
		{"", ""},

		// Stop words are left out with the punctuation around them, and a
		// trailing one takes the prefix with it, as in to_tsquery.
		{"what's the config?", `"config?"*`},
		{"(the) notes", `"notes"*`},
		{"how-to guide", `"how-to" AND "guide"*`},
		{"registers the", `"registers"`},
		{"notes -the", `"notes"`},

		// Exclusions with only stop words to follow follow the first one.
		{"the -draft", `"the" NOT "draft"`},
		{"-draft all -archived", `"all" NOT "draft" NOT "archived"`},
		{"-the -draft", ""},
	} {
		if got := ftsQuery(c.in); got != c.want {
			t.Errorf("ftsQuery(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestOnlyStopWords(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"the", true},
		{"it's in", true},
		{"-the or", true},
		{"== ->", true},
		{"the config", false},

		// An exclusion is a term to_tsquery keeps, though FTS5 cannot
		// match it alone.
		{"-draft", false},
		{"--force", false},
	} {
		if got := onlyStopWords(c.in); got != c.want {
			t.Errorf("onlyStopWords(%q) = %v, want %v", c.in, got, c.want)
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

// TestNodeWebSearchQuery ports the webSearchQuery cases of
// PostgresSearchProvider.test.ts to ftsQuery. FTS5 takes each term quoted,
// and its tokenizer splits the term into words as it split the indexed
// text, so punctuation needs no escaping: where tsquery joins words with &
// and <->, a term here is a phrase of the words in it. Single quotes are
// not phrase delimiters in either, and the tokenizer drops them.
func TestNodeWebSearchQuery(t *testing.T) {
	for _, group := range []struct {
		name  string
		cases []struct{ in, want string }
	}{
		{"should correctly sanitize query", []struct{ in, want string }{
			{"one/two", `"one/two"*`},
			{`one\two`, `"one\two"*`},
			{"test''", `"test''"*`},
		}},
		{"should wildcard unquoted queries", []struct{ in, want string }{
			{"test", `"test"*`},
			{"'", ""},
			{"'quoted'", `"'quoted'"*`},
		}},

		// to_tsquery then drops the stop words, which ftsQuery leaves out.
		{"should wildcard multi-word queries", []struct{ in, want string }{
			{"this is a test", `"test"*`},
			{"these tests run", `"tests" AND "run"*`},
		}},
		{"should not wildcard quoted queries", []struct{ in, want string }{
			{`"this is a test"`, `"this is a test"`},
		}},
		{"should strip interleaved trailing operator and escape characters", []struct{ in, want string }{
			{`"plugins"\&`, `"plugins"`},
		}},
		{"should strip a leading join operator", []struct{ in, want string }{
			{"' foo", `"foo"*`},
		}},
		{"should not escape colons outside of a phrase", []struct{ in, want string }{
			{"hoffe, gehts gut :) bei", `"hoffe," AND "gehts" AND "gut" AND "bei"*`},
			{"sub:title:here", `"sub:title:here"*`},
		}},
		{"should escape colons inside a phrase", []struct{ in, want string }{
			{`"sub:title:here"`, `"sub:title:here"`},
			{"'sub:title'", `"'sub:title'"*`},
		}},
	} {
		t.Run(group.name, func(t *testing.T) {
			for _, c := range group.cases {
				if got := ftsQuery(c.in); got != c.want {
					t.Errorf("ftsQuery(%q) = %q, want %q", c.in, got, c.want)
				}
			}
		})
	}
}
