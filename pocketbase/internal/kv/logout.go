package kv

import (
	"net/http"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// logoutTTL is how long a logout token is kept: as long as a session.
const logoutTTL = 90 * 24 * time.Hour

// LogoutTokenStore keeps the token an identity provider needs to sign a
// person out (such as an OIDC id_token for RP-initiated logout), as
// server/utils/LogoutTokenStore.ts. The token stays on the server; the
// browser only gets a random session id in a cookie scoped to the provider's
// logout route.
type LogoutTokenStore struct {
	kv       *Store
	provider string
	// domain returns the cookie's domain for a request, as getCookieDomain.
	domain func(e *core.RequestEvent) string
}

// NewLogoutTokenStore returns the logout token store of provider. domain
// gives the cookie's domain for a request (empty for a host-only cookie),
// and should match the session cookie's.
func NewLogoutTokenStore(app core.App, provider string, domain func(e *core.RequestEvent) string) *LogoutTokenStore {
	if domain == nil {
		domain = func(*core.RequestEvent) string { return "" }
	}
	return &LogoutTokenStore{kv: New(app), provider: provider, domain: domain}
}

// Persist stores token and sets the cookie that finds it again. Failures are
// logged and otherwise ignored, as signing in must not fail because of them.
func (s *LogoutTokenStore) Persist(e *core.RequestEvent, token string) {
	sessionID := security.RandomString(32)
	if err := s.kv.Set(s.key(sessionID), token, logoutTTL); err != nil {
		e.App.Logger().Warn("Failed to persist logout token", "provider", s.provider, "error", err)
		return
	}
	s.setCookie(e, sessionID, int(logoutTTL.Seconds()))
}

// Consume returns the stored token, if any, deletes it and clears the
// cookie.
func (s *LogoutTokenStore) Consume(e *core.RequestEvent) string {
	var token string
	if c, err := e.Request.Cookie(s.cookieName()); err == nil && c.Value != "" {
		t, _, err := s.kv.GetDel(s.key(c.Value))
		if err != nil {
			e.App.Logger().Warn("Failed to read logout token", "provider", s.provider, "error", err)
		}
		token = t
	}
	s.setCookie(e, "", -1)
	return token
}

func (s *LogoutTokenStore) key(sessionID string) string {
	return "logout_token:" + s.provider + ":" + sessionID
}

func (s *LogoutTokenStore) cookieName() string {
	return s.provider + "Session"
}

func (s *LogoutTokenStore) setCookie(e *core.RequestEvent, value string, maxAge int) {
	e.SetCookie(&http.Cookie{
		Name:     s.cookieName(),
		Value:    value,
		Path:     "/auth/" + s.provider + ".logout",
		Domain:   s.domain(e),
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   api.IsSecure(e),
		SameSite: http.SameSiteLaxMode,
	})
}
