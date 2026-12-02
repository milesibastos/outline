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
