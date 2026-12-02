package api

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
		{"/api/documents.info", []string{"/api/documents.list"}, false},
		{"/api/documents.info", []string{"/api/documents.*"}, true},
		{"/api/documents.info", []string{"/api/*.info"}, true},
		{"/api/documents.info", []string{"/api/documents.list:read"}, false},
		{"/api/documents.info", []string{"bad scope", "documents:read"}, true},
		{"/api/documents.info", nil, false},
		{"/api/documents.info?foo=bar", []string{"/api/documents.info"}, true},
		{"/api/documents.create#foo/api/documents.info", []string{"/api/documents.info"}, false},
		{"/api/documents.info#foo/api/documents.create", []string{"/api/documents.info"}, true},
		{"/api/documents.create?x=1#foo/api/documents.info", []string{"/api/documents.info"}, false},
		{"/api/documents.create#foo/api/documents.info", []string{"read"}, false},
	} {
		if got := CanAccess(c.path, c.scopes); got != c.want {
			t.Errorf("CanAccess(%q, %q) = %v, want %v", c.path, c.scopes, got, c.want)
		}
	}
}
