package auth

import (
	"net/url"

	"github.com/pocketbase/pocketbase/core"
)

// RealtimeSession reads who a live updates subscription is for, as the Node
// server's websocket authenticate does: the session in the accessToken
// cookie, or a session token in an Authorization bearer header. API keys
// are refused, as they never opened the websocket. A missing or rejected
// session is an *Error.
func RealtimeSession(e *core.RequestEvent, cfg Config) (*Session, error) {
	s, err := sessionUser(e, cfg)
	if err != nil {
		return nil, err
	}
	if s.authType != AuthTypeApp {
		return nil, errAuthentication("API keys cannot subscribe to live updates")
	}
	return &Session{Account: s.account, Team: s.team, User: s.user}, nil
}

// WriteError answers with Outline's error for err.
func WriteError(e *core.RequestEvent, err *Error) error { return apiError(e, err) }

// TeamURL is Team.url: the workspace's custom domain, its subdomain when
// cloud hosted, or the URL setting.
func TeamURL(cfg Config, team *core.Record) string {
	if domain := team.GetString("domain"); domain != "" {
		return DomainURL(cfg, domain)
	}
	if u := teamURL(cfg, team); u != "" {
		return u
	}
	return cfg.URL
}

// DomainURL is the URL of a custom domain, with the URL setting's scheme
// and port, as Team.url and Share.canonicalUrl build it.
func DomainURL(cfg Config, domain string) string {
	scheme, host := "https", domain
	if u, err := url.Parse(cfg.URL); err == nil {
		if u.Scheme != "" {
			scheme = u.Scheme
		}
		if port := u.Port(); port != "" {
			host += ":" + port
		}
	}
	return scheme + "://" + host
}

// AllowedDomains returns the workspace's allowed sign-in domains.
func AllowedDomains(app core.App, teamID string) ([]string, error) {
	return allowedDomains(app, teamID)
}
