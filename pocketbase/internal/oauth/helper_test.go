package oauth_test

import (
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/oauth"
)

// Mirrors server/utils/oauth/OAuthHelper.test.ts and the
// isPrivateUseSchemeUrl tests of shared/utils/urls.test.ts.
func TestIsValidRedirectURI(t *testing.T) {
	for _, uri := range []string{
		"https://example.com/callback",
		"https://example.com:8443/callback?state=1",
		"https://localhost/callback",
		"http://localhost/callback",
		"http://localhost:54321/callback",
		"http://127.0.0.1:8080/callback",
		"http://[::1]:8080/callback",
		"com.example.app:/oauth2redirect",
		"myapp://callback",
	} {
		if !oauth.IsValidRedirectURI(uri) {
			t.Errorf("expected %q to be accepted", uri)
		}
	}
	for _, uri := range []string{
		"not-a-url",
		"",
		"http://evil.com/callback",
		"https://example.com/callback#fragment",
		"https://*.example.com/callback",
		"*",
		"ftp://example.com/callback",
		"ws://example.com/callback",
		"wss://example.com/callback",
		"blob:https://example.com/550e8400-e29b-41d4-a716-446655440000",
		"javascript:alert(1)",
		"data:text/html,hello",
		"file:///etc/passwd",
		"https://example.com/call\nback",
		"https://example.com/call back",
		"https:/example.com/callback",
		"https:example.com/callback",
	} {
		if oauth.IsValidRedirectURI(uri) {
			t.Errorf("expected %q to be rejected", uri)
		}
	}
}

func TestIsPrivateUseSchemeURL(t *testing.T) {
	for _, uri := range []string{
		"com.example.app:/oauth2redirect", "myapp://callback", "myapp://callback?x=1",
		"MyApp://callback", "myapp:a", "myapp:/a",
	} {
		if !oauth.IsPrivateUseSchemeURL(uri) {
			t.Errorf("expected %q to be a private-use scheme URL", uri)
		}
	}
	for _, uri := range []string{
		"http://example.com", "https://example.com", "ftp://example.com", "wss://example.com",
		"javascript:alert(1)", "JavaScript:alert(1)", "data:text/html,hi", "vbscript:msgbox",
		"file:///etc/passwd", "blob:https://example.com/x", "about:blank",
		"", "myapp:", "myapp:/", "myapp://", "callback", "/relative/path", " myapp://callback", "myapp://call back",
	} {
		if oauth.IsPrivateUseSchemeURL(uri) {
			t.Errorf("expected %q not to be a private-use scheme URL", uri)
		}
	}
}

func TestIsRegisteredRedirectURI(t *testing.T) {
	registered := []string{"https://example.com/callback", "http://127.0.0.1:3000/callback", "http://localhost/cb"}
	for uri, want := range map[string]bool{
		"https://example.com/callback":      true,
		"https://example.com/callback?x=1":  false,
		"https://example.com:8443/callback": false,
		// Loopback URIs match on any port.
		"http://127.0.0.1:54321/callback": true,
		"http://localhost:8080/cb":        true,
		"http://127.0.0.1:54321/other":    false,
		"http://[::1]:54321/callback":     false,
	} {
		if got := oauth.IsRegisteredRedirectURI(registered, uri); got != want {
			t.Errorf("IsRegisteredRedirectURI(%q) = %v, want %v", uri, got, want)
		}
	}

	// Loopback URIs compare as new URL() serializes them: an empty path is
	// "/" and the host is lowercase.
	for registered, uri := range map[string]string{
		"http://127.0.0.1/":     "http://127.0.0.1:5000",
		"http://127.0.0.1":      "http://127.0.0.1:5000/",
		"http://localhost:3000": "http://LOCALHOST:5000/",
	} {
		if !oauth.IsRegisteredRedirectURI([]string{registered}, uri) {
			t.Errorf("expected %q to match %q", uri, registered)
		}
	}
}

// The validator.js isURL defaults the model validators rely on.
func TestIsURL(t *testing.T) {
	for _, uri := range []string{
		"https://example.com/<script>", "https://example.com./cb", "https://example.123/cb", "",
	} {
		if oauth.IsURL(uri, true) {
			t.Errorf("expected IsURL(%q) to be false", uri)
		}
	}
	for _, uri := range []string{"https://localhost/cb", "https://my_host.example.com/cb", "https://127.0.0.1:8080/cb"} {
		if !oauth.IsURL(uri, true) {
			t.Errorf("expected IsURL(%q) to be true", uri)
		}
	}

	for _, value := range []string{"", "/logo.png", "https://example.com/logo.png", "example.com/logo.png"} {
		if !oauth.IsURLOrRelativePath(value) {
			t.Errorf("expected IsURLOrRelativePath(%q) to be true", value)
		}
	}
	for _, value := range []string{
		"//evil.com/logo.png", "/logo<script>.png", "https://localhost/logo.png", "https://my_host.example.com/logo.png",
		"javascript:alert(1)",
	} {
		if oauth.IsURLOrRelativePath(value) {
			t.Errorf("expected IsURLOrRelativePath(%q) to be false", value)
		}
	}
}

func TestAuthMethods(t *testing.T) {
	if oauth.ClientTypeForAuthMethod("client_secret_post") != "confidential" || oauth.ClientTypeForAuthMethod("none") != "public" ||
		oauth.AuthMethodForClientType("confidential") != "client_secret_post" || oauth.AuthMethodForClientType("public") != "none" {
		t.Fatal("unexpected mapping between auth methods and client types")
	}
}
