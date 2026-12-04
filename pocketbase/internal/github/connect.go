package github

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// nonceCookie holds the nonce the web app put in the OAuth state
// (GitHubOAuthNonceCookie).
const nonceCookie = "githubOAuthNonce"

// settingsPath is GitHubUtils.url, the GitHub settings page.
const settingsPath = "/settings/integrations/github"

// errorURL is GitHubUtils.errorUrl.
func errorURL(reason string) string { return settingsPath + "?error=" + url.QueryEscape(reason) }

// oauthState is OAuthState in plugins/github/shared/GitHubUtils.ts.
type oauthState struct {
	TeamID string `json:"teamId"`
	Nonce  string `json:"nonce"`
}

// The setup actions GitHub sends back (SetupAction).
const (
	setupInstall = "install"
	setupRequest = "request"
)

func (p *Plugin) bindRoutes(se *core.ServeEvent) {
	se.Router.GET("/api/github.callback", p.callback).Bind(auth.PluginCallback(p.deps.Auth, "/api/github.callback", integrations.SettingsError(settingsPath, "unauthenticated"), validateCallback)...)
	se.Router.POST("/api/github.webhooks", p.receiveWebhook).Bind(
		api.Envelope(),
		integrations.ValidateWebhook(integrations.WebhookCheck{
			SecretKey: func(*core.RequestEvent) (string, error) { return p.cfg.WebhookSecret, nil },
			Signature: func(e *core.RequestEvent) string {
				_, sig, _ := strings.Cut(e.Request.Header.Get("X-Hub-Signature-256"), "=")
				return sig
			},
		}),
	)
}

// validateCallback is GitHubCallbackSchema.
func validateCallback(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	action := q.Get("setup_action")
	switch {
	case !q.Has("state"):
		return api.ValidationError("query.state: Invalid input: expected string, received undefined")
	case action != setupInstall && action != setupRequest:
		return api.ValidationError(`query.setup_action: Invalid option: expected one of "install"|"request"`)
	case q.Has("installation_id") && !isNumber(q.Get("installation_id")):
		return api.ValidationError("query.installation_id: Invalid input: expected number, received NaN")
	}
	if err := auth.CheckCodeOrError(q); err != nil {
		return err
	}
	if action == setupInstall && !q.Has("installation_id") {
		return api.ValidationError("query: installation_id is required for installation")
	}
	return e.Next()
}

// isNumber reports whether s coerces to a finite number, as
// z.coerce.number() requires.
func isNumber(s string) bool {
	_, ok := parseNumber(s)
	return ok
}

// parseNumber is s as a finite number.
func parseNumber(s string) (float64, bool) {
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}

// installation is an app installation the user can reach (GET
// /user/installations).
type installation struct {
	ID          int64             `json:"id"`
	TargetType  string            `json:"target_type"`
	Account     *account          `json:"account"`
	Permissions map[string]string `json:"permissions"`
}

// callback is where GitHub sends the admin back after they installed the
// app: it saves the installation as an embed integration and returns to the
// GitHub settings page.
func (p *Plugin) callback(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	if errParam := q.Get("error"); errParam != "" {
		return e.Redirect(http.StatusFound, errorURL(errParam))
	}
	if q.Get("setup_action") == setupRequest {
		// GitHubUtils.installRequestUrl: an organization owner must approve.
		return e.Redirect(http.StatusFound, settingsPath+"?install_request=true")
	}
	rawState := q.Get("state")
	state := auth.ParseOAuthState[oauthState](rawState)
	if state == nil {
		return api.ValidationError("Invalid state")
	}
	if err := auth.VerifyOAuthStateNonce(e, p.deps.Auth, nonceCookie, state.Nonce); err != nil {
		return err
	}
	r := service.NewRequest(e, p.deps)
	if !policy.CanCreateIntegration(r.Actor) {
		return api.AuthorizationError()
	}

	ctx := e.Request.Context()
	token, err := p.gh.userToken(ctx, q.Get("code"), rawState)
	if err != nil {
		return err
	}
	id, _ := parseNumber(q.Get("installation_id"))
	inst, err := p.findInstallation(ctx, token, id)
	if err != nil {
		return err
	}
	if inst == nil {
		return e.Redirect(http.StatusFound, errorURL("unauthenticated"))
	}
	access, err := p.canManageInstallation(ctx, token, inst)
	if err != nil {
		return err
	}
	if access != accessAllowed {
		return e.Redirect(http.StatusFound, errorURL(access))
	}

	// An installation the user may manage is on an account.
	user, teamID := r.Actor.User, r.Actor.TeamID()
	account := map[string]any{"id": inst.Account.ID, "name": inst.Account.Login, "avatarUrl": inst.Account.AvatarURL}
	err = e.App.RunInTransaction(func(tx core.App) error {
		authn, err := integrations.SaveAuthentication(tx, p.deps.SecretKey, map[string]any{
			"service": Service, "userId": user.Id, "teamId": teamID, "scopes": scopes(inst.Permissions),
		})
		if err != nil {
			return err
		}
		rec, err := records.NewIn(tx, integrations.Collection)
		if err != nil {
			return err
		}
		rec.Load(map[string]any{
			"service": Service, "type": policy.IntegrationTypeEmbed, "userId": user.Id, "teamId": teamID,
			"authenticationId": authn.Id,
			"settings":         map[string]any{"github": map[string]any{"installation": map[string]any{"id": inst.ID, "account": account}}},
		})
		return tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(rec)
	})
	if err != nil {
		return err
	}
	return e.Redirect(http.StatusFound, settingsPath)
}

// findInstallation is the installation with the id among those the user
// can reach, or nil.
func (p *Plugin) findInstallation(ctx context.Context, token string, id float64) (*installation, error) {
	var found *installation
	err := p.gh.paginate(ctx, "/user/installations", token, func(raw json.RawMessage) (int, error) {
		var page struct {
			Installations []installation `json:"installations"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, err
		}
		for i := range page.Installations {
			if float64(page.Installations[i].ID) == id {
				found = &page.Installations[i]
				return 0, nil
			}
		}
		return len(page.Installations), nil
	})
	return found, err
}

// The access a user has to an installation (InstallationAccess), which a
// refused callback names in its error.
const (
	accessAllowed           = "allowed"
	accessDenied            = "denied"
	accessMissingPermission = "missing_permission"
)

// canManageInstallation is GitHub.canManageInstallation: the user must own
// the personal account the app is installed on, or be an active admin of
// the organization.
func (p *Plugin) canManageInstallation(ctx context.Context, token string, inst *installation) (string, error) {
	if inst.Account == nil || inst.Account.Login == "" {
		return accessDenied, nil
	}
	if inst.TargetType == "User" {
		var user struct {
			ID int64 `json:"id"`
		}
		if err := p.gh.request(ctx, http.MethodGet, "/user", token, &user); err != nil {
			return "", err
		}
		if user.ID == inst.Account.ID {
			return accessAllowed, nil
		}
		return accessDenied, nil
	}
	if inst.TargetType != "Organization" {
		return accessDenied, nil
	}
	if inst.Permissions["members"] == "" {
		return accessMissingPermission, nil
	}
	var membership struct {
		State string `json:"state"`
		Role  string `json:"role"`
	}
	err := p.gh.request(ctx, http.MethodGet, "/user/memberships/orgs/"+url.PathEscape(inst.Account.Login), token, &membership)
	var apiErr *apiError
	switch {
	case errors.As(err, &apiErr) && (apiErr.Status == http.StatusForbidden || apiErr.Status == http.StatusNotFound):
		return accessDenied, nil
	case err != nil:
		return "", err
	case membership.State == "active" && membership.Role == "admin":
		return accessAllowed, nil
	}
	return accessDenied, nil
}
