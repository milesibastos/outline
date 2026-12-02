package urls

import (
	"net/url"
	"strings"
)

// IsInternal reports whether href links inside the app at baseURL, like
// isInternalUrl in shared/utils/urls.ts on the server: relative paths are
<<<<<<< HEAD
// internal, and so are absolute URLs on baseURL's host and port.
=======
// internal, and so are absolute URLs on baseURL's host and port. Hosts are
// compared without case or a trailing dot, and a scheme's default port is
// the same as no port, as parseDomain compares them.
>>>>>>> claude/project-thread-h0tkf1-webhooks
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
<<<<<<< HEAD
	return strings.EqualFold(base.Hostname(), target.Hostname()) && base.Port() == target.Port()
=======
	baseHost, basePort := hostAndPort(base)
	host, port := hostAndPort(target)
	return baseHost == host && basePort == port
}

// defaultPorts are the ports WHATWG URL parsing leaves out of a URL.
var defaultPorts = map[string]string{"http": "80", "https": "443", "ws": "80", "wss": "443", "ftp": "21"}

// hostAndPort returns u's lower case host name without a trailing dot, and
// its port, empty when it is the scheme's default.
func hostAndPort(u *url.URL) (string, string) {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	if port == defaultPorts[strings.ToLower(u.Scheme)] {
		port = ""
	}
	return host, port
>>>>>>> claude/project-thread-h0tkf1-webhooks
}
