package urls

import (
	"net/url"
	"strings"
)

// IsInternal reports whether href links inside the app at baseURL, like
// isInternalUrl in shared/utils/urls.ts on the server: relative paths are
// internal, and so are absolute URLs on baseURL's host and port.
func IsInternal(baseURL, href string) bool {
	if href == "" {
		return false
	}
	if strings.HasPrefix(href, "/") {
		return true
	}
	base, err := url.Parse(baseURL)
	if err != nil || base.Host == "" {
		return false
	}
	target, err := url.Parse(href)
	if err != nil {
		return false
	}
	return strings.EqualFold(base.Hostname(), target.Hostname()) && base.Port() == target.Port()
}
