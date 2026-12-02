package urls

import "testing"

func TestHeadingSlug(t *testing.T) {
	for text, want := range map[string]string{
		"Installation":          "h-installation",
		"Getting Started!":      "h-getting-started",
		"  What's new? (v2.0) ": "h-whats-new-v20",
		"Über uns":              "h-uber-uns",
		"日本語":                   "h-日本語",
		"a - b":                 "h-a-b",

		// slugify's table, not the slug library's, and NFC first.
		"Q&A":         "h-qanda",
		"Pros & Cons": "h-pros-and-cons",
		"100% uptime": "h-100percent-uptime",
		"Cafe\u0301":  "h-cafe",
		"שׁלום":       "h-שׁלום",
		"Объявления":  "h-obuyavleniya",
	} {
		if got := HeadingSlug(text); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
	var s HeadingSlugger
	for _, want := range []string{"h-a", "h-a-1", "h-a-1-1"} {
		text := "A"
		if want == "h-a-1-1" {
			text = "A 1"
		}
		if got := s.Slug(text); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
