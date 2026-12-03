package urls

import (
	"net/url"
	"strings"
)

// IsURL is isUrl in shared/utils/urls.ts with its default options: an
// absolute URL with a host, of any protocol but the script and file ones.
func IsURL(s string) bool {
	if strings.Contains(s, "\n") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "javascript", "file", "vbscript", "data":
		return false
	}
	return u.Host != "" || strings.HasPrefix(u.Opaque, "//") || strings.HasPrefix(u.Opaque, "http")
}
