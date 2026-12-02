package auth

import (
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/urls"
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
	return urls.BaseDomain(cfg.URL)
}

// IsCustomDomain is parseDomain(host).custom in shared/utils/domains.ts for
// a bare hostname: whether host is outside the base domain, which is the URL
// setting's host without a reserved first label such as "app". Unlike
// parseDomain, it does not strip a scheme, userinfo, port or path, so host
// must have none; a trailing root dot is ignored.
func IsCustomDomain(cfg Config, host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	base := urls.BaseDomain(cfg.URL)
	return host != base && !strings.HasSuffix(host, "."+base)
}
