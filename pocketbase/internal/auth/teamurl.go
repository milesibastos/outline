package auth

import "github.com/pocketbase/pocketbase/core"

// TeamURL is Team.url outside a request: the workspace's own URL when cloud
// hosted, otherwise the URL setting.
func TeamURL(cfg Config, team *core.Record) string {
	if u := teamURL(cfg, team); u != "" {
		return u
	}
	return cfg.URL
}
