package auth

import (
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// TeamIDForRequest is getTeamFromContext(ctx, { includeOAuthState: false })?.id:
// the workspace a request is for, by its host when cloud hosted and the
// newest workspace otherwise, or "" when there is none.
func TeamIDForRequest(e *core.RequestEvent, cfg Config) (string, error) {
	team, err := teamForHost(e.App, cfg, requestHost(e))
	if err != nil || team == nil {
		return "", err
	}
	return team.Id, nil
}

// IsCustomDomain is parseDomain(host).custom in shared/utils/domains.ts:
// whether host is outside the base domain, which is the URL setting's host
// without a reserved first label such as "app".
func IsCustomDomain(cfg Config, host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	base := baseDomain(cfg)
	return host != base && !strings.HasSuffix(host, "."+base)
}
