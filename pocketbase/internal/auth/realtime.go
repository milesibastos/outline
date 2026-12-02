package auth

import (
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

// DomainURL is the URL of a custom domain, with the URL setting's scheme
// and port, as Team.url and Share.canonicalUrl build it.
func DomainURL(cfg Config, domain string) string { return hostURL(cfg, domain) }

// ShareURL is Share.canonicalUrl: the share's custom domain, or its path
// under the team's URL.
func ShareURL(cfg Config, team, share *core.Record) string {
	if domain := share.GetString("domain"); domain != "" {
		return DomainURL(cfg, domain)
	}
	id := share.GetString("urlId")
	if id == "" {
		id = share.Id
	}
	return TeamURL(cfg, team) + "/s/" + id
}
