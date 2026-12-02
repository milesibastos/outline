package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/router"
)

// CSRF token names, as in shared/constants.ts.
const (
	// CSRFCookieName is the cookie that carries the token over HTTP.
	CSRFCookieName = "csrfToken"
	// CSRFSecureCookieName is the host-bound cookie used on secure origins,
	// which a sibling subdomain cannot write.
	CSRFSecureCookieName = "__Host-csrfToken"
	// CSRFHeaderName is the request header the web client sends the token in.
	CSRFHeaderName = "X-CSRF-Token"
	// CSRFFieldName is the form field that can carry the token instead.
	CSRFFieldName = "_csrf"
)

// CSRFError is the error for a cookie-authenticated mutation without a valid
// CSRF token, as in server/errors.ts.
func CSRFError(msg string) error {
	return &Error{http.StatusForbidden, "csrf_error", msg}
}

// AttachCSRFToken returns a middleware that gives safe requests (GET, HEAD,
// OPTIONS) a CSRF token cookie readable by the web client, keeping a valid
// existing one, like attachCSRFToken in server/middlewares/csrf.ts. Tokens
// are signed with secret in the Node server's format, so either server
// accepts the other's tokens.
func AttachCSRFToken(secret string) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineAttachCSRFToken",
		Func: func(e *core.RequestEvent) error {
			switch e.Request.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
			default:
				return e.Next()
			}
			name := csrfCookieName(e)
			if c, err := e.Request.Cookie(name); err == nil && validCSRFToken(c.Value, secret) {
				return e.Next()
			}
			raw := make([]byte, 16)
			if _, err := rand.Read(raw); err != nil {
				return err
			}
			e.SetCookie(&http.Cookie{
				Name:     name,
				Value:    hex.EncodeToString(raw) + "." + signCSRF(raw, secret),
				Path:     "/",
				HttpOnly: false,
				Secure:   IsSecure(e),
				SameSite: http.SameSiteLaxMode,
			})
			return e.Next()
		},
	}
}

// BindCSRFToken binds AttachCSRFToken to every route of r once, however many
// ported features call it.
func BindCSRFToken(r *router.Router[*core.RequestEvent], secret string) {
	h := AttachCSRFToken(secret)
	// Not Unbind then Bind: Unbind also excludes the middleware from the
	// routes already added.
	if !slices.ContainsFunc(r.Middlewares, func(m *hook.Handler[*core.RequestEvent]) bool { return m.Id == h.Id }) {
		r.Bind(h)
	}
}

// RequireCSRFToken returns a middleware that applies VerifyCSRFToken to a
// route that changes data.
func RequireCSRFToken(secret, sessionCookie string) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineRequireCSRFToken",
		Func: func(e *core.RequestEvent) error {
			if err := VerifyCSRFToken(e, secret, sessionCookie); err != nil {
				return err
			}
			return e.Next()
		},
	}
}

// VerifyCSRFToken checks the double-submit CSRF token of a request that is
// authenticated by the sessionCookie cookie, like verifyCSRFToken in
// server/middlewares/csrf.ts. Requests with an Authorization header or
// without a session cookie are not exposed to CSRF and pass.
//
// @param e the request.
// @param secret the key tokens are signed with (SECRET_KEY).
// @param sessionCookie the name of the session cookie.
// @return a CSRFError when the token is missing, invalid or mismatched.
func VerifyCSRFToken(e *core.RequestEvent, secret, sessionCookie string) error {
	if e.Request.Header.Get("Authorization") != "" {
		return nil
	}
	if _, err := e.Request.Cookie(sessionCookie); err != nil {
		return nil
	}
	c, err := e.Request.Cookie(csrfCookieName(e))
	if err != nil || c.Value == "" {
		return CSRFError("CSRF token missing from cookie")
	}
	input := e.Request.Header.Get(CSRFHeaderName)
	if input == "" && (e.Request.MultipartForm != nil || e.Request.PostForm != nil) {
		// Only a form that is already parsed is read, so the body is not
		// consumed before the route binds it.
		input = e.Request.FormValue(CSRFFieldName)
	}
	if input == "" {
		return CSRFError("CSRF token missing from request")
	}
	if !validCSRFToken(c.Value, secret) || !validCSRFToken(input, secret) {
		return CSRFError("CSRF token invalid or malformed")
	}
	if !hmac.Equal([]byte(c.Value), []byte(input)) {
		return CSRFError("CSRF token mismatch")
	}
	return nil
}

// csrfCookieName resolves the cookie name the same way when attaching and
// verifying, so the host-bound cookie cannot be swapped for the weaker one.
func csrfCookieName(e *core.RequestEvent) string {
	if IsSecure(e) {
		return CSRFSecureCookieName
	}
	return CSRFCookieName
}

// IsSecure reports whether the request came over HTTPS, directly or through
// a proxy that says so in X-Forwarded-Proto.
func IsSecure(e *core.RequestEvent) bool {
	return e.IsTLS() || strings.EqualFold(e.Request.Header.Get("X-Forwarded-Proto"), "https")
}

func signCSRF(raw []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}

// validCSRFToken checks a "<hex token>.<hex HMAC-SHA256>" bundle.
func validCSRFToken(bundled, secret string) bool {
	if secret == "" {
		return false
	}
	tokenHex, sig, ok := strings.Cut(bundled, ".")
	if !ok || tokenHex == "" || sig == "" {
		return false
	}
	raw, err := hex.DecodeString(tokenHex)
	if err != nil {
		return false
	}
	return hmac.Equal([]byte(sig), []byte(signCSRF(raw, secret)))
}
