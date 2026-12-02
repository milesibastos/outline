package files

import "testing"

// The cases follow the content-disposition package's tests. Node sends
// header strings as ISO-8859-1 bytes, so the expected values do too.
func TestContentDisposition(t *testing.T) {
	for _, tc := range []struct{ kind, name, want string }{
		{"attachment", "", "attachment"},
		{"attachment", "plans.pdf", `attachment; filename="plans.pdf"`},
		{"attachment", "/path/to/plans.pdf", `attachment; filename="plans.pdf"`},
		{"inline", "the \"plans\".pdf", `inline; filename="the \"plans\".pdf"`},
		{"attachment", "«plans».pdf", "attachment; filename=\"\xabplans\xbb.pdf\""},
		{"attachment", "планы.pdf", `attachment; filename="?????.pdf"; filename*=UTF-8''%D0%BF%D0%BB%D0%B0%D0%BD%D1%8B.pdf`},
		{"attachment", "€ rates.pdf", `attachment; filename="? rates.pdf"; filename*=UTF-8''%E2%82%AC%20rates.pdf`},
		{"attachment", "the%20plans.pdf", `attachment; filename="the%20plans.pdf"; filename*=UTF-8''the%2520plans.pdf`},
		{"attachment", "🗺️ Road Map.md", `attachment; filename="??? Road Map.md"; filename*=UTF-8''%F0%9F%97%BA%EF%B8%8F%20Road%20Map.md`},
	} {
		if got := ContentDisposition(tc.kind, tc.name); got != tc.want {
			t.Errorf("ContentDisposition(%q, %q) = %s, want %s", tc.kind, tc.name, got, tc.want)
		}
	}
}
