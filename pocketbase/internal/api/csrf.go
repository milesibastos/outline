package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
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
			if !isSafeMethod(e) {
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
			e.SetCookie(csrfCookie(e, hex.EncodeToString(raw)+"."+signCSRF(raw, secret)))
			return e.Next()
		},
	}
}

// ClearCSRFCookie is clearCSRFCookie (server/utils/csrf.ts): it expires the
// CSRF cookie, so that the next safe request mints a fresh token. Call it
// when the session changes hands, on sign-in and sign-out.
func ClearCSRFCookie(e *core.RequestEvent) {
	c := csrfCookie(e, "")
	c.Expires = time.Unix(0, 0)
	e.SetCookie(c)
}

// csrfCookie is the CSRF cookie of the request with a value, readable by
// the web client.
func csrfCookie(e *core.RequestEvent, value string) *http.Cookie {
	return &http.Cookie{
		Name:     csrfCookieName(e),
		Value:    value,
		Path:     "/",
		HttpOnly: false,
		Secure:   IsSecure(e),
		SameSite: http.SameSiteLaxMode,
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

// isSafeMethod reports whether the request's method changes nothing.
func isSafeMethod(e *core.RequestEvent) bool {
	switch e.Request.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// VerifyCSRFToken checks the double-submit CSRF token of a request that is
// authenticated by the sessionCookie cookie, like verifyCSRFToken in
// server/middlewares/csrf.ts. Safe methods, API routes that a read-only API
// key may call (the web client sends no token to them, though some still
// write, such as collections.export), requests with an Authorization header
// and requests without a session cookie pass.
//
// @param e the request.
// @param secret the key tokens are signed with (SECRET_KEY).
// @param sessionCookie the name of the session cookie.
// @return a CSRFError when the token is missing, invalid or mismatched.
func VerifyCSRFToken(e *core.RequestEvent, secret, sessionCookie string) error {
	if isSafeMethod(e) {
		return nil
	}

	// As shouldProtectRequest, an API route that a read-only API key may call
	// is not checked: the web client sends no token to it. Some of these
	// routes still write, such as collections.export and documents.search.
	if path := e.Request.URL.Path; strings.HasPrefix(path, "/api/") && CanAccess(path, []string{"read"}) {
		return nil
	}
	if e.Request.Header.Get("Authorization") != "" {
		return nil
	}

	// An empty session cookie authenticates nothing, as in Node, where it is
	// not a cookie transport.
	if c, err := e.Request.Cookie(sessionCookie); err != nil || c.Value == "" {
		return nil
	}
	c, err := e.Request.Cookie(csrfCookieName(e))
	if err != nil || c.Value == "" {
		return CSRFError("CSRF token missing from cookie")
	}
	input := e.Request.Header.Get(CSRFHeaderName)
	if input == "" {
		// Forms are parsed here, as koa-body parses the body before this
		// check; net/http keeps the parsed form for ReadBody, so a form it
		// cannot parse is refused here. JSON bodies are left unread for the
		// route.
		switch t, _, _ := mime.ParseMediaType(e.Request.Header.Get("Content-Type")); t {
		case "application/x-www-form-urlencoded":
			if err := e.Request.ParseForm(); err != nil {
				if errors.Is(err, apis.ErrRequestEntityTooLarge) {
					return apis.ErrRequestEntityTooLarge
				}
				return InvalidRequestError("invalid form body")
			}
		case "multipart/form-data":
			if err := parseMultipartBody(e); err != nil {
				return err
			}
		}

		// The body's field only, as Node reads it from the parsed body, not
		// the query string.
		if e.Request.MultipartForm != nil || e.Request.PostForm != nil {
			input = e.Request.PostFormValue(CSRFFieldName)
		}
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

// RequestScheme is the scheme the request was made with, behind a proxy too.
//
// @param e the request.
// @return "https" or "http".
func RequestScheme(e *core.RequestEvent) string {
	if e.IsTLS() || strings.EqualFold(e.Request.Header.Get("X-Forwarded-Proto"), "https") {
		return "https"
	}
	return "http"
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
	return RequestScheme(e) == "https"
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
