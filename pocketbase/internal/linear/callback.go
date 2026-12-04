package linear

import (
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// What plugins/linear/shared/LinearUtils.ts shares with the web app.
const (
	// settingsPath is the Linear settings page.
	settingsPath = "/settings/integrations/linear"

	// nonceCookie holds the nonce the web app put in the OAuth state
	// (LinearOAuthNonceCookie).
	nonceCookie = "linearOAuthNonce"

	// callbackPath is where Linear sends the user back.
	callbackPath = "/api/linear.callback"
)

func (p *Plugin) bindRoutes(se *core.ServeEvent) {
	se.Router.GET(callbackPath, integrations.OAuthCallback(p.deps, integrations.Callback{
		Name: "Linear", ErrorURL: integrations.SettingsErrors(settingsPath), NonceCookie: nonceCookie,
		Authorize: policy.CanCreateIntegration, FailureReason: "unknown", Install: p.install,
	})).Bind(auth.PluginCallback(p.deps.Auth, callbackPath, integrations.SettingsError(settingsPath, "unauthenticated"), integrations.ValidateExclusiveCallback)...)
}

// install is the end of linear.callback: it stores the token and the
// workspace as an embed integration, and copies the workspace's logo.
func (p *Plugin) install(r *service.Request, code string) (string, error) {
	// The calls to Linear happen outside the transaction, which would
	// otherwise hold SQLite's only writer while they wait.
	token, err := p.oauthAccess(r.Ctx, code)
	if err != nil {
		return "", err
	}
	org, err := p.installedWorkspace(r.Ctx, token.AccessToken)
	if err != nil {
		return "", err
	}

	user, teamID := r.Actor.User, r.Actor.TeamID()
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		data := token.Columns()
		data["service"], data["userId"], data["teamId"] = Service, user.Id, teamID
		data["scopes"] = strings.Split(token.Scope, " ")
		authn, err := integrations.SaveAuthentication(tx, p.deps.SecretKey, data)
		if err != nil {
			return err
		}
		ws := workspace{ID: org.ID, Name: org.Name, Key: org.URLKey, LogoURL: org.LogoURL}
		rec, err := records.NewIn(tx, integrations.Collection)
		if err != nil {
			return err
		}
		rec.Load(map[string]any{
			"service": Service, "type": policy.IntegrationTypeEmbed, "userId": user.Id, "teamId": teamID,
			"authenticationId": authn.Id, "settings": map[string]any{"linear": settings{Workspace: ws}},
		})
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{Name: "create"})).Save(rec); err != nil {
			return err
		}
		if ws.LogoURL == "" {
			return nil
		}

		// The logo copy is optional, so failing to queue it does not undo the
		// install, as the Node server schedules it after the commit.
		if err := p.deps.Jobs.Enqueue(tx, integrations.UploadLogoTask, integrations.LogoProps{
			IntegrationID: rec.Id, LogoURL: ws.LogoURL, SettingsPath: []string{"linear", "workspace", "logoUrl"}, TokenDomain: "linear.app",
		}); err != nil {
			tx.Logger().Warn("Failed to queue the Linear workspace logo copy", "integrationId", rec.Id, "error", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return settingsPath, nil
}
