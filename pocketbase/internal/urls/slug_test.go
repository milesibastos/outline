package urls

import "testing"

func TestParseDocumentSlug(t *testing.T) {
	for _, tc := range []struct{ link, want string }{
		{"https://app.outline.dev/doc/my-doc-y4j4tR4UuV", "my-doc-y4j4tR4UuV"},
		{"https://app.outline.dev/doc/my-doc-y4j4tR4UuV/edit", "my-doc-y4j4tR4UuV"},
		{"/doc/my-doc-y4j4tR4UuV?commentId=1", "my-doc-y4j4tR4UuV"},
		{"https://app.outline.dev/collection/abc", ""},
		{"https://app.outline.dev/doc", ""},
		{"not a url", ""},
	} {
		if got := ParseDocumentSlug("https://app.outline.dev", tc.link); got != tc.want {
			t.Errorf("ParseDocumentSlug(%q) = %q, want %q", tc.link, got, tc.want)
		}
	}
}
