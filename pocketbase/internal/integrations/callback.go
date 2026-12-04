package integrations

import (
	"net/http"
	"net/url"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Callback configures OAuthCallback.
type Callback struct {
	// Name names the service in logs, such as "Gitlab".
	Name string

	// ErrorURL is where an error lands: the plugin's settings page with
	// the error, as SettingsErrors makes it.
	ErrorURL func(reason string) string

	// NonceCookie holds the nonce the flow's state must carry.
	NonceCookie string

	// Authorize is who may connect the service; anyone else gets a 403.
	// It is required, so that a plugin cannot leave the check out by
	// mistake: one that any member may connect passes AnyMember.
	Authorize func(*policy.Actor) bool

	// FailureReason is the error a failed Install lands on ErrorURL
	// with, such as "unauthenticated" or "unknown".
	FailureReason string

	// Install exchanges the code and saves the integration, returning where
	// to send the user.
	Install func(r *service.Request, code string) (string, error)
}

// AnyMember is the Authorize of a callback that every member of the team
// may finish, such as a personal linked account's.
func AnyMember(*policy.Actor) bool { return true }

// OAuthCallback is the handler of the callback a service sends the user
// back to, behind auth.PluginCallback. An error the service sent goes back
// to the settings page. Otherwise the state's nonce must match the cookie
// and the user must be authorized; Install then runs, and its failures
// are logged as the service's and land on the settings page with
// FailureReason.
func OAuthCallback(deps service.Deps, c Callback) func(e *core.RequestEvent) error {
	if c.Authorize == nil {
		panic("integrations: the " + c.Name + " callback has no Authorize")
	}
	if c.ErrorURL == nil {
		panic("integrations: the " + c.Name + " callback has no ErrorURL")
	}
	return func(e *core.RequestEvent) error {
		q := e.Request.URL.Query()
		if errParam := q.Get("error"); errParam != "" {
			return e.Redirect(http.StatusFound, c.ErrorURL(errParam))
		}
		state := auth.ParseOAuthState[struct {
			Nonce string `json:"nonce"`
		}](q.Get("state"))
		if state == nil {
			return api.ValidationError("Invalid state")
		}
		if err := auth.VerifyOAuthStateNonce(e, deps.Auth, c.NonceCookie, state.Nonce); err != nil {
			return err
		}
		r := service.NewRequest(e, deps)
		if !c.Authorize(r.Actor) {
			return api.AuthorizationError()
		}
		to, err := c.Install(r, q.Get("code"))
		if err != nil {
			e.App.Logger().Error("Encountered error during "+c.Name+" OAuth callback", "error", err)
			to = c.ErrorURL(c.FailureReason)
		}
		return e.Redirect(http.StatusFound, to)
	}
}

// SettingsError is a plugin's settings page showing an error
// (GitLabUtils.errorUrl and the like).
func SettingsError(settingsPath, reason string) string {
	return settingsPath + "?error=" + url.QueryEscape(reason)
}

// SettingsErrors is the Callback.ErrorURL of a plugin whose errors land on
// its settings page with only the error.
func SettingsErrors(settingsPath string) func(reason string) string {
	return func(reason string) string { return SettingsError(settingsPath, reason) }
}

// ValidateCallback is the query schema of the GitLab and Gitea callbacks:
// a state, and a code or an error, which may come together.
func ValidateCallback(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	switch {
	case !q.Has("state"):
		return api.ValidationError("query.state: Invalid input: expected string, received undefined")
	case q.Get("code") == "" && q.Get("error") == "":
		return api.ValidationError("query: one of code or error is required")
	}
	return e.Next()
}

// ValidateExclusiveCallback is the query schema of the Slack, Linear and
// Figma callbacks, where the code and the error also exclude each other
// (auth.CheckCodeOrError).
func ValidateExclusiveCallback(e *core.RequestEvent) error {
	if !e.Request.URL.Query().Has("state") {
		return api.ValidationError("query.state: Invalid input: expected string, received undefined")
	}
	if err := auth.CheckCodeOrError(e.Request.URL.Query()); err != nil {
		return err
	}
	return e.Next()
}
