package auth

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// What the plugins that connect a service through OAuth share
// (server/utils/oauth.ts and server/middlewares/apexAuthRedirect.ts): the
// Slack, GitHub, GitLab, Linear, Figma and Notion callbacks.

// AuthTypeSlack is a request from Slack, made as the user whose Slack
// account is linked (the hooks of the Slack plugin).
const AuthTypeSlack = "slack"

// GenerateOAuthStateNonce is generateOAuthStateNonce: a random nonce, kept
// for ten minutes in a cookie, for the state of an OAuth flow the server
// starts. The callback checks it with VerifyOAuthStateNonce.
func GenerateOAuthStateNonce(e *core.RequestEvent, cfg Config, cookieName string) string {
	nonce := security.RandomString(32)
	e.SetCookie(&http.Cookie{
		Name: cookieName, Value: nonce, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Expires: time.Now().Add(10 * time.Minute), Domain: cookieDomain(cfg, requestHost(e)),
	})
	return nonce
}

// VerifyOAuthStateNonce is verifyOAuthStateNonce: the nonce in an OAuth
// state must match the one-time cookie the web app set when it started the
// flow. The cookie is cleared whatever the outcome.
func VerifyOAuthStateNonce(e *core.RequestEvent, cfg Config, cookieName, stateNonce string) error {
	cookie, _ := e.Request.Cookie(cookieName)
	e.SetCookie(&http.Cookie{
		Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Domain: cookieDomain(cfg, requestHost(e)),
	})
	switch {
	case cookie == nil || cookie.Value == "":
		return errOAuthStateMismatch("OAuth state cookie was missing")
	case stateNonce == "":
		return errOAuthStateMismatch("State returned in OAuth flow was missing")
	case subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(stateNonce)) != 1:
		return errOAuthStateMismatch("State returned in OAuth flow did not match")
	}
	return nil
}

// ApexAuthRedirect is the apexAuthRedirect middleware, for the callbacks of
// external flows that return to the URL setting's host. A request with a
// session goes through. Without one, the user is sent on to their
// workspace's host, where their session cookie is, to finish there:
// teamID reads the workspace from the request (its OAuth state), and
// redirectPath gives the URL to finish on. When there is no such workspace
// the user lands on errorPath.
func ApexAuthRedirect(cfg Config, teamID func(e *core.RequestEvent) string, redirectPath func(e *core.RequestEvent, team *core.Record) string, errorPath string) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineApexAuthRedirect",
		Func: func(e *core.RequestEvent) error {
			if user, _ := CurrentUser(e); user != nil {
				return e.Next()
			}
			id := teamID(e)
			if id == "" {
				return e.Redirect(http.StatusFound, errorPath)
			}
			team, err := LiveRecord(e.App, "teams", id)
			if err != nil {
				e.App.Logger().Error("Error fetching team", "error", err)
			}
			if team == nil {
				return e.Redirect(http.StatusFound, errorPath)
			}
			base := BaseDomain(cfg)
			if sub, ok := strings.CutSuffix(requestHost(e), "."+base); ok && base != "" && sub == team.GetString("subdomain") {
				return e.Redirect(http.StatusFound, "/")
			}

			// The workspace may be served from this very host (self-hosted,
			// or a custom domain), where there is no session either: sending
			// the browser there again would loop, so it signs in instead.
			target := redirectPath(e, team)
			if u, err := url.Parse(target); err == nil && (u.Host == "" || strings.EqualFold(u.Hostname(), requestHost(e))) {
				return e.Redirect(http.StatusFound, "/")
			}
			return api.RedirectOnClient(e, target)
		},
	}
}

// ParseOAuthState is the parseState of the plugins' utils: the JSON state
// of an OAuth flow, or nil when it is not JSON.
func ParseOAuthState[S any](raw string) *S {
	var s S
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil
	}
	return &s
}

// PluginCallback returns the middlewares of the callback a service sends
// the user back to at path, at the end of a plugin's OAuth flow: the API
// envelope, the optional session, validate (the route's query schema),
// then ApexAuthRedirect to the workspace named by the state's teamId,
// which finishes at path there, or to settingsPath?error=unauthenticated.
func PluginCallback(cfg Config, path, settingsPath string, validate func(e *core.RequestEvent) error) []*hook.Handler[*core.RequestEvent] {
	return PluginCallbackTo(cfg, path, settingsPath+"?error=unauthenticated", validate)
}

// PluginCallbackTo is PluginCallback for a plugin whose settings page
// takes more than the error, which lands on errorPath instead.
func PluginCallbackTo(cfg Config, path, errorPath string, validate func(e *core.RequestEvent) error) []*hook.Handler[*core.RequestEvent] {
	return []*hook.Handler[*core.RequestEvent]{
		api.Envelope(),
		OptionalUser(cfg),
		{Func: validate},
		ApexAuthRedirect(cfg,
			func(e *core.RequestEvent) string {
				if s := ParseOAuthState[struct {
					TeamID string `json:"teamId"`
				}](e.Request.URL.Query().Get("state")); s != nil {
					return s.TeamID
				}
				return ""
			},
			func(e *core.RequestEvent, team *core.Record) string {
				return TeamURL(cfg, team) + path + "?" + e.Request.URL.RawQuery
			},
			errorPath),
	}
}

// CheckCodeOrError is the refinements the callbacks' schemas share: the
// service sends back a code or an error, never both.
func CheckCodeOrError(q url.Values) error {
	code, errParam := q.Get("code"), q.Get("error")
	switch {
	case code == "" && errParam == "":
		return api.ValidationError("query: one of code or error is required")
	case code != "" && errParam != "":
		return api.ValidationError("query: code and error cannot both be present")
	}
	return nil
}

func errOAuthStateMismatch(message string) *Error {
	return newError("state_mismatch", http.StatusBadRequest, message)
}
