package auth

import "testing"

// Cases from shared/helpers/AuthenticationHelper.test.ts.
func TestCanAccess(t *testing.T) {
	for _, c := range []struct {
		path   string
		scopes []string
		want   bool
	}{
		{"/api/documents.info", []string{"*"}, true},
		{"/api/documents.info", []string{"read"}, true},
		{"/api/documents.update", []string{"read"}, false},
		{"/api/documents.update", []string{"write"}, true},
		{"/api/documents.create", []string{"create"}, true},
		{"/api/documents.create", []string{"read"}, false},
		{"/api/documents.list", []string{"documents:read"}, true},
		{"/api/collections.list", []string{"documents:read"}, false},
		{"/api/documents.list?x=1#y", []string{"/api/documents.list"}, true},
		{"/api/documents.info", []string{"/api/documents.list"}, false},
		{"/api/documents.info", []string{"/api/documents.*"}, true},
		{"/api/documents.info", []string{"/api/*.info"}, true},
		{"/api/documents.info", []string{"/api/documents.list:read"}, false},
		{"/api/documents.info", []string{"bad scope", "documents:read"}, true},
		{"/api/documents.info", nil, false},
	} {
		if got := canAccess(c.path, c.scopes); got != c.want {
			t.Errorf("canAccess(%q, %q) = %v, want %v", c.path, c.scopes, got, c.want)
		}
	}
}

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
