package auth

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// BaseURL is env.URL, or the request's origin when URL is not set.
func BaseURL(cfg Config, e *core.RequestEvent) string {
	if cfg.URL != "" {
		return cfg.URL
	}
	return api.RequestScheme(e) + "://" + e.Request.Host
}

// TeamBaseURL is Team.url: the workspace's own URL when cloud hosted,
// otherwise BaseURL.
func TeamBaseURL(cfg Config, e *core.RequestEvent, team *core.Record) string {
	if u := teamURL(cfg, team); u != "" {
		return u
	}
	return BaseURL(cfg, e)
}
