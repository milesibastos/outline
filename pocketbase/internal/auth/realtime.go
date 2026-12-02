package auth

import "github.com/pocketbase/pocketbase/core"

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
