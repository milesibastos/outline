package auth

import "github.com/pocketbase/pocketbase/core"

// TeamURL is Team.url: the workspace's custom domain, its own URL when
// cloud hosted, otherwise the URL setting.
func TeamURL(cfg Config, team *core.Record) string {
	if domain := team.GetString("domain"); domain != "" {
		return DomainURL(cfg, domain)
	}
	if u := teamURL(cfg, team); u != "" {
		return u
	}
	return cfg.URL
}
