package oauth

import "testing"

// Ports server/models/validators/IsUrlList.test.ts: an OAuth client's
// redirectUris.
func TestIsUrlList(t *testing.T) {
	for _, c := range []struct {
		title string
		lists [][]string
		valid bool
	}{
		{"should allow http and https urls", [][]string{{"https://example.com/callback", "http://localhost:8080"}}, true},
		{"should allow urls without a top-level domain", [][]string{{"https://internal/callback"}}, true},
		{"should allow private-use schemes for native apps", [][]string{{"com.example.app:/oauth2redirect", "myapp://callback"}}, true},
		{"should reject schemes that can execute or embed content", [][]string{{"javascript:alert(1)"}, {"data:text/html,hi"}, {"file:///etc/passwd"}}, false},
		{"should reject urls without a protocol", [][]string{{"callback"}, {"example.com/callback"}}, false},
		{"should reject a private-use scheme without a destination", [][]string{{"myapp:"}, {"myapp:/"}}, false},
		{"should reject duplicate urls", [][]string{{"myapp://callback", "myapp://callback"}}, false},
	} {
		t.Run(c.title, func(t *testing.T) {
			for _, uris := range c.lists {
				if err := validateRedirectURIs(uris); (err == nil) != c.valid {
					t.Errorf("validateRedirectURIs(%q) = %v", uris, err)
				}
			}
		})
	}
}
