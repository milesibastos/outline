package urls

import "testing"

// Expected values come from Outline's slug library (slug@11, rfc3986 mode,
// remove /[.]/g).
func TestSlugifyMatchesNode(t *testing.T) {
	cases := [][2]string{
		{"Hello World!", "hello-world"},
		{"Café au lait", "cafe-au-lait"},
		{"a.b.c", "abc"},
		{"Ünïcödé", "unicode"},
		{"  ", "ica"},
		{"foo_bar~baz", "foo_bar~baz"},
		{"Привет мир", "privet-mir"},
		{"emoji 🎉 test", "emoji-test"},
		{"C++ & Go", "c-go"},
		{"Ação ß Œ æ", "acao-ss-oe-ae"},
		{"100% sure?", "100-sure"},
		{"--x--", "x"},
		{"Ελληνικά", "ellhnika"},
		{"x  y", "x-y"},
		{"It's", "its"},
		{"a/b", "ab"},
		{"Straße nbsp", "strasse-nbsp"},
		{"Tab\there", "tab-here"},
		{"ӘҒ test", "aegh-test"},
		{"🎉", "8joiq"},
		{"x-y_z~1.2", "x-y_z~12"},
	}
	for _, c := range cases {
		if got := Slugify(c[0]); got != c[1] {
			t.Errorf("Slugify(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}

func TestPaths(t *testing.T) {
	if got := DocumentPath("Hello World", "abcDEF1234"); got != "/doc/hello-world-abcDEF1234" {
		t.Fatal(got)
	}
	if got := DocumentPath("", "abcDEF1234"); got != "/doc/untitled-abcDEF1234" {
		t.Fatal(got)
	}
	if got := CollectionPath("Engineering", "abcDEF1234"); got != "/collection/engineering-abcDEF1234" {
		t.Fatal(got)
	}
}

func TestParseID(t *testing.T) {
	if u, s := ParseID("3F2504E0-4F89-41D3-9A0C-0305E82C3301"); u != "3f2504e0-4f89-41d3-9a0c-0305e82c3301" || s != "" {
		t.Fatal(u, s)
	}
	if u, s := ParseID("hello-world-abcDEF1234"); u != "" || s != "abcDEF1234" {
		t.Fatal(u, s)
	}
	if u, s := ParseID("abcDEF1234"); u != "" || s != "abcDEF1234" {
		t.Fatal(u, s)
	}
	if u, s := ParseID("bad id"); u != "" || s != "" {
		t.Fatal(u, s)
	}
	if id := NewURLID(); len(id) != 10 {
		t.Fatal(id)
	}
}
