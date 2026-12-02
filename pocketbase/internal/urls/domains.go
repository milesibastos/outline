package urls

import (
	"net/url"
	"slices"
	"strings"
)

// ReservedSubdomains is RESERVED_SUBDOMAINS in shared/utils/domains.ts.
var ReservedSubdomains = []string{
	"about", "account", "admin", "advertising", "api", "app", "assets",
	"archive", "beta", "billing", "blog", "cache", "cdn", "code", "community",
	"dashboard", "developer", "developers", "forum", "help", "home", "http",
	"https", "imap", "localhost", "mail", "marketing", "mcp", "mobile",
	"multiplayer", "new", "news", "newsletter", "ns1", "ns2", "ns3", "ns4",
	"password", "profile", "realtime", "sandbox", "script", "scripts", "setup",
	"signin", "signup", "site", "smtp", "support", "status", "static", "stats",
	"test", "update", "updates", "ws", "wss", "web", "websockets", "www",
	"www1", "www2", "www3", "www4",
}

// BaseDomain is getBaseDomain in shared/utils/domains.ts: the host of
// Outline's URL setting without a reserved first label, so
// "https://app.example.com" gives "example.com".
func BaseDomain(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if first, rest, ok := strings.Cut(host, "."); ok && slices.Contains(ReservedSubdomains, first) {
		return rest
	}
	return host
}
