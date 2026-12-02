package oauth

import (
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// This file ports server/utils/oauth/OAuthHelper.ts and the URL helpers of
// shared/utils/urls.ts it uses.

// MCPScopes are the scopes the MCP endpoint advertises to clients.
var MCPScopes = []string{"read", "write"}

// GrantTypes are the grant types the authorization server supports.
var GrantTypes = []string{"authorization_code", "refresh_token"}

// ResponseTypes are the response types the authorization server supports.
var ResponseTypes = []string{"code"}

// TokenEndpointAuthMethods are the client authentication methods of the
// token endpoint.
var TokenEndpointAuthMethods = []string{"client_secret_post", "none"}

// Client types.
const (
	ClientConfidential = "confidential"
	ClientPublic       = "public"
)

// ClientTypeForAuthMethod is the client type of a token endpoint
// authentication method: clients that authenticate with a secret are
// confidential, all others are public.
func ClientTypeForAuthMethod(method string) string {
	if method == "client_secret_post" {
		return ClientConfidential
	}
	return ClientPublic
}

// AuthMethodForClientType is the token endpoint authentication method a
// client of the type must use.
func AuthMethodForClientType(clientType string) string {
	if clientType == ClientConfidential {
		return "client_secret_post"
	}
	return "none"
}

var (
	redirectURIForbidden = regexp.MustCompile(`[\s#*]`)
	httpAuthority        = regexp.MustCompile(`(?i)^https?://`)
)

// IsValidRedirectURI reports whether uri may be an OAuth redirect URI.
// HTTPS is required, except for loopback addresses (RFC 8252 §7.3) and
// private-use schemes (RFC 8252 §7.1) used by native apps. Fragments and
// wildcards are rejected.
func IsValidRedirectURI(uri string) bool {
	if redirectURIForbidden.MatchString(uri) {
		return false
	}
	if IsPrivateUseSchemeURL(uri) {
		return true
	}
	// The "//" authority delimiter is required, which new URL() would
	// otherwise repair.
	if !httpAuthority.MatchString(uri) || !IsURL(uri, true, "http", "https") {
		return false
	}
	return strings.HasPrefix(strings.ToLower(uri), "https:") || IsLoopbackURI(uri)
}

// IsRegisteredRedirectURI reports whether uri matches one of the registered
// redirect URIs. Loopback URIs match on any port, because native apps
// choose a free port at run time (RFC 8252 §7.3); others must match exactly.
func IsRegisteredRedirectURI(registered []string, uri string) bool {
	if slices.Contains(registered, uri) {
		return true
	}
	if !IsLoopbackURI(uri) {
		return false
	}
	requested, ok := withoutPort(uri)
	return ok && slices.ContainsFunc(registered, func(r string) bool {
		other, ok := withoutPort(r)
		return ok && IsLoopbackURI(r) && other == requested
	})
}

func withoutPort(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", false
	}
	u.Host = hostWithoutPort(u)
	return u.String(), true
}

// hostWithoutPort is u's host without its port, keeping IPv6 brackets.
func hostWithoutPort(u *url.URL) string {
	host := u.Hostname()
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// IsLoopbackURI is isLoopbackUri: whether uri targets localhost, 127.0.0.1
// or [::1].
func IsLoopbackURI(uri string) bool {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// nonPrivateUseSchemes are the schemes that are not a native app's own.
var nonPrivateUseSchemes = []string{
	"http", "https", "ftp", "ws", "wss", "file", "data", "javascript",
	"vbscript", "blob", "about",
}

var whitespace = regexp.MustCompile(`\s`)

// IsPrivateUseSchemeURL is isPrivateUseSchemeUrl: a URL with a scheme of
// its own, such as com.example.app:/callback, and a destination after it.
func IsPrivateUseSchemeURL(text string) bool {
	if whitespace.MatchString(text) {
		return false
	}
	u, err := url.Parse(text)
	if err != nil || u.Scheme == "" {
		return false
	}
	if slices.Contains(nonPrivateUseSchemes, strings.ToLower(u.Scheme)) {
		return false
	}
	path := u.Path
	if u.Opaque != "" {
		path = u.Opaque
	}
	return u.Host != "" || (path != "" && path != "/")
}

var (
	hostLabel = regexp.MustCompile(`^[\p{L}\p{N}_](?:[\p{L}\p{N}_-]*[\p{L}\p{N}_])?$`)
	urlScheme = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// IsURL approximates validator.js isURL with require_tld false and
// allow_underscores: a URL with one of the protocols (validator's default
// http, https and ftp when none are given) and a valid host. Without
// requireProtocol a URL with no scheme, like "example.com/x", passes too.
func IsURL(text string, requireProtocol bool, protocols ...string) bool {
	if text == "" || len(text) > 2083 || whitespace.MatchString(text) || strings.HasPrefix(text, "mailto:") {
		return false
	}
	if len(protocols) == 0 {
		protocols = []string{"http", "https", "ftp"}
	}
	hasScheme := urlScheme.MatchString(text) && strings.Contains(text, "://")
	switch {
	case hasScheme:
	case requireProtocol:
		return false
	case strings.HasPrefix(text, "//"):
		text = "http:" + text
	default:
		text = "http://" + text
	}
	u, err := url.Parse(text)
	if err != nil || !slices.Contains(protocols, strings.ToLower(u.Scheme)) || u.Host == "" {
		return false
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n <= 0 || n > 65535 {
			return false
		}
	}
	return isHost(u.Hostname())
}

func isHost(host string) bool {
	if host == "" {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	host = strings.TrimSuffix(host, ".")
	for _, label := range strings.Split(host, ".") {
		if len(label) > 63 || !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// IsURLOrRelativePath is the IsUrlOrRelativePath validator: isURL with
// require_host and require_protocol off, so a path such as "/logo.png" is
// accepted.
func IsURLOrRelativePath(text string) bool {
	if text == "" {
		return true
	}
	if strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "//") {
		return !whitespace.MatchString(text)
	}
	return IsURL(text, false)
}

var containsURLPattern = regexp.MustCompile(`(www\.|file:|http:|https:)[^\s]+[\w]`)

// ContainsURL is containsUrl: whether text holds something that looks like
// a URL.
func ContainsURL(text string) bool { return containsURLPattern.MatchString(text) }
