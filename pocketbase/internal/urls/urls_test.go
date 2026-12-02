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

func TestCanonicalUUID(t *testing.T) {
	for id, want := range map[string]string{
		"6f1c7a1e-0000-4000-8000-000000000000":          "6f1c7a1e-0000-4000-8000-000000000000",
		"6F1C7A1E-0000-4000-8000-00000000000A":          "6f1c7a1e-0000-4000-8000-00000000000a",
		"{6f1c7a1e-0000-4000-8000-000000000000}":        "",
		"6f1c7a1e000040008000000000000000":              "",
		"urn:uuid:6f1c7a1e-0000-4000-8000-000000000000": "",
	} {
		got, ok := CanonicalUUID(id)
		if got != want || ok != (want != "") {
			t.Errorf("CanonicalUUID(%q) = %q, %v", id, got, ok)
		}
	}
}

// Expected values come from Node's encodeURI.
func TestEncodeURIMatchesNode(t *testing.T) {
	for s, want := range map[string]string{
		"../Target.textbundle":   "../Target.textbundle",
		"assets/my file (1).png": "assets/my%20file%20(1).png",
		"Café/ü 🚀.md":            "Caf%C3%A9/%C3%BC%20%F0%9F%9A%80.md",
		"a%b[c]{d}|e^`\"<>\\":    "a%25b%5Bc%5D%7Bd%7D%7Ce%5E%60%22%3C%3E%5C",
		"!~*'();/?:@&=+$,#":      "!~*'();/?:@&=+$,#",
	} {
		if got := EncodeURI(s); got != want {
			t.Errorf("EncodeURI(%q) = %q, want %q", s, got, want)
		}
	}
}

// Ports the isInternalUrl tests of shared/utils/urls.test.ts, plus a few
// more cases.
func TestIsInternal(t *testing.T) {
	base := "https://example.com:3000"
	for href, want := range map[string]bool{
		"":                             false,
		"https://example.com:4000":     false,
		"https://example.com":          false,
		"/drafts":                      true,
		"https://example.com:3000/doc": true,
		"https://EXAMPLE.com:3000/doc": true,
		"https://other.com:3000/doc":   false,
		"mailto:someone@example.com":   false,
	} {
		if got := IsInternal(base, href); got != want {
			t.Errorf("IsInternal(%q) = %v, want %v", href, got, want)
		}
	}
	if IsInternal("", "https://example.com/") {
		t.Error("IsInternal with no base URL")
	}

	// Default ports and a trailing dot name the same host, as in parseDomain.
	for href, want := range map[string]bool{
		"https://example.com:443/doc":  true,
		"http://example.com:80/doc":    true,
		"https://example.com./doc":     true,
		"https://example.com:8443/doc": false,
	} {
		if got := IsInternal("https://example.com", href); got != want {
			t.Errorf("IsInternal(%q) = %v, want %v", href, got, want)
		}
	}
}
