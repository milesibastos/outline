package auth

import "testing"

// Mirrors the canAccess tests of server/models/oauth/OAuthAuthentication.test.ts.
func TestOAuthCanAccess(t *testing.T) {
	for _, tc := range []struct {
		path  string
		scope []string
		want  bool
	}{
		{"/mcp", []string{"read"}, true},
		{"/mcp/", []string{"read"}, true},
		{"/mcp", []string{}, false},
		{"/mcp", []string{"documents:read,documents:write"}, false},
		{"/oauth/revoke", []string{"read"}, true},
		{"/oauth/revoke", []string{}, true},
		{"/api/documents.list", []string{"read"}, true},
		{"/api/documents.update", []string{"read"}, false},
		{"/api/documents.update", []string{"write"}, true},
	} {
		if got := oauthCanAccess(tc.path, tc.scope); got != tc.want {
			t.Errorf("oauthCanAccess(%q, %v) = %v, want %v", tc.path, tc.scope, got, tc.want)
		}
	}
}

func TestIsValidScope(t *testing.T) {
	for scope, want := range map[string]bool{
		"read": true, "documents:write": true, "/api/documents.list": true, "*": true, "/api/*.*": true,
		"documents:read,documents:write": false, "": false, "admin": false,
	} {
		if got := IsValidScope(scope, true); got != want {
			t.Errorf("IsValidScope(%q) = %v, want %v", scope, got, want)
		}
	}
	if IsValidScope("*", false) || IsValidScope("/api/*.*", false) || !IsValidScope("read", false) {
		t.Error("root wildcards must be refused without allowRootWildcard")
	}
}
