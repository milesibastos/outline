package auth

import "testing"

func TestNormalizeScope(t *testing.T) {
	for in, want := range map[string]string{
		"documents.info":      "/api/documents.info",
		"/documents.info":     "/api/documents.info",
		"/api/documents.info": "/api/documents.info",
		"documents:read":      "documents:read",
		"read":                "read",
		"*":                   "*",
		" collections.list  ": "/api/collections.list",
	} {
		if got := normalizeScope(in); got != want {
			t.Errorf("normalizeScope(%q) = %q, want %q", in, got, want)
		}
	}
}
