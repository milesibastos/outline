package auth

import (
	"net/url"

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

// TeamURL is Team.url: the workspace's custom domain, else its subdomain
// when cloud hosted, else the URL setting.
func TeamURL(cfg Config, team *core.Record) string {
	if domain := team.GetString("domain"); domain != "" {
		if u := hostURL(cfg, domain); u != "" {
			return u
		}
	}
	if u := teamURL(cfg, team); u != "" {
		return u
	}
	return cfg.URL
}

// hostURL is the origin of host with the URL setting's scheme and port, or
// "" when the URL setting does not parse.
func hostURL(cfg Config, host string) string {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Host == "" {
		return ""
	}
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	return (&url.URL{Scheme: u.Scheme, Host: host}).String()
}
