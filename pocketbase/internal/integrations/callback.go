package integrations

import (
	"net/http"
	"net/url"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// OAuthCallback is the handler of the callback a self-hosted service, such
// as a GitLab or Gitea instance, sends an admin back to, behind
// auth.PluginCallback. An error the service sent goes back to
// settingsPath. Otherwise the state's nonce must match nonceCookie and the
// user must be an admin; install then exchanges the code and saves the
// integration, returning where to send them. Its failures are logged as
// the service's and land on settingsPath with error=unauthenticated.
func OAuthCallback(deps service.Deps, name, settingsPath, nonceCookie string, install func(r *service.Request, code string) (string, error)) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		q := e.Request.URL.Query()
		if errParam := q.Get("error"); errParam != "" {
			return e.Redirect(http.StatusFound, SettingsError(settingsPath, errParam))
		}
		state := auth.ParseOAuthState[struct {
			Nonce string `json:"nonce"`
		}](q.Get("state"))
		if state == nil {
			return api.ValidationError("Invalid state")
		}
		if err := auth.VerifyOAuthStateNonce(e, deps.Auth, nonceCookie, state.Nonce); err != nil {
			return err
		}
		r := service.NewRequest(e, deps)
		if !policy.CanCreateIntegration(r.Actor) {
			return api.AuthorizationError()
		}
		to, err := install(r, q.Get("code"))
		if err != nil {
			e.App.Logger().Error("Encountered error during "+name+" OAuth callback", "error", err)
			to = SettingsError(settingsPath, "unauthenticated")
		}
		return e.Redirect(http.StatusFound, to)
	}
}

// SettingsError is a plugin's settings page showing an error
// (GitLabUtils.errorUrl and the like).
func SettingsError(settingsPath, reason string) string {
	return settingsPath + "?error=" + url.QueryEscape(reason)
}

// ValidateCallback is the query schema of the GitLab and Gitea callbacks,
// which unlike the others' (auth.CheckCodeOrError) take a code and an
// error together.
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
