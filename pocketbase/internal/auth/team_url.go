package auth

import "github.com/pocketbase/pocketbase/core"

// TeamURL is Team.url: the workspace's custom domain, else its subdomain
// when cloud hosted, else the URL setting.
func TeamURL(cfg Config, team *core.Record) string {
	if u := teamURL(cfg, team); u != "" {
		return u
	}
	return cfg.URL
}
