package auth

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// TeamForRequest is getTeamFromContext in server/utils/passport.ts, for
// routes outside this package: the newest workspace when self-hosted,
// otherwise the one whose custom domain or subdomain the request came from.
// It returns nil when there is none.
func TeamForRequest(e *core.RequestEvent, cfg Config) (*core.Record, error) {
	return teamForHost(e.App, cfg, RequestHost(e))
}

// RequestHost is the request's hostname, lowercased and without the port.
func RequestHost(e *core.RequestEvent) string {
	return requestHost(e)
}

// BaseDomain is getBaseDomain in shared/utils/domains.ts: the URL setting's
// host without a reserved first label, under which workspaces have their
// subdomains when cloud hosted.
func BaseDomain(cfg Config) string {
	return baseDomain(cfg)
}

// IsCustomDomain is parseDomain(host).custom in shared/utils/domains.ts:
// whether host is outside the base domain, which is the URL setting's host
// without a reserved first label such as "app".
func IsCustomDomain(cfg Config, host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	base := baseDomain(cfg)
	return host != base && !strings.HasSuffix(host, "."+base)
}

// TeamURL is Team.url: the workspace's custom domain, its subdomain of the
// base domain when cloud hosted, or else the URL setting.
func TeamURL(cfg Config, team *core.Record) string {
	if domain := team.GetString("domain"); domain != "" {
		return HostURL(cfg, domain)
	}
	if u := teamURL(cfg, team); u != "" {
		return u
	}
	return cfg.URL
}

// HostURL is the origin of host with the URL setting's scheme and port, as
// Team.url and Share.canonicalUrl build it for a custom domain.
func HostURL(cfg Config, host string) string {
	u, err := url.Parse(cfg.URL)
	if err != nil {
		return ""
	}
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	return (&url.URL{Scheme: u.Scheme, Host: host}).String()
}

// IsTeamURL is Team.isTeamUrl: whether raw is on the workspace's host.
func IsTeamURL(cfg Config, team *core.Record, raw string) bool {
	return raw != "" && hostOf(raw) == hostOf(TeamURL(cfg, team))
}

// hostOf is parseDomain(raw).host (normalizeUrl in shared/utils/domains.ts):
// the lowercased host of a URL or hostname, without scheme, userinfo, port
// or trailing dot.
func hostOf(raw string) string {
	s := raw
	if loc := schemeSlashes.FindStringIndex(s); loc != nil {
		s = s[:loc[0]] + s[loc[1]:]
	}
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, `/\?#`); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	s, _, _ = strings.Cut(s, ":")
	return strings.TrimSuffix(strings.ToLower(s), ".")
}

// schemeSlashes is what normalizeUrl strips first.
var schemeSlashes = regexp.MustCompile(`(?i)(https?:)?//`)
