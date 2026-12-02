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

// FollowOnClient answers a link from an email without follow with a page
// that follows it in the browser (ctx.redirectOnClient(href +
// "&follow=true")), and reports whether it answered. Emails leave follow
// out so that link scanners that fetch them do not act on them. The page
// links under BaseURL, as the email does, so a proxy that rewrites the Host
// header does not break it.
func FollowOnClient(cfg Config, e *core.RequestEvent) (bool, error) {
	if e.Request.URL.Query().Get("follow") != "" {
		return false, nil
	}
	return true, api.RedirectOnClient(e, BaseURL(cfg, e)+e.Request.URL.RequestURI()+"&follow=true")
}
