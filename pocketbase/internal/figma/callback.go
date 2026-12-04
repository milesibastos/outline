package figma

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// What plugins/figma/shared/FigmaUtils.ts shares with the web app.
const (
	// settingsPath is the Figma settings page.
	settingsPath = "/settings/integrations/figma"

	// nonceCookie holds the nonce the web app put in the OAuth state
	// (FigmaOAuthNonceCookie).
	nonceCookie = "figmaOAuthNonce"

	// callbackPath is where Figma sends the user back.
	callbackPath = "/api/figma.callback"
)

// scopes are FigmaUtils.oauthScopes.
var scopes = []string{"current_user:read", "file_metadata:read"}

// bindRoutes binds figma.callback. Any member links their own account, so
// there is no admin check.
func (p *Plugin) bindRoutes(se *core.ServeEvent) {
	se.Router.GET(callbackPath, integrations.OAuthCallback(p.deps, integrations.Callback{
		Name: "Figma", ErrorURL: integrations.SettingsErrors(settingsPath), NonceCookie: nonceCookie, Authorize: integrations.AnyMember, FailureReason: "unknown", Install: p.install,
	})).Bind(auth.PluginCallback(p.deps.Auth, callbackPath, integrations.SettingsError(settingsPath, "unauthenticated"), integrations.ValidateExclusiveCallback)...)
}

// install is the end of figma.callback: it stores the token and the
// account as the user's linked account, and copies the account's avatar.
func (p *Plugin) install(r *service.Request, code string) (string, error) {
	// The calls to Figma happen outside the transaction, which would
	// otherwise hold SQLite's only writer while they wait.
	token, err := p.oauthAccess(r.Ctx, code)
	if err != nil {
		return "", err
	}
	m, err := p.installedAccount(r.Ctx, token.AccessToken)
	if err != nil {
		return "", err
	}

	user, teamID := r.Actor.User, r.Actor.TeamID()
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		data := token.Columns()
		data["service"], data["userId"], data["teamId"], data["scopes"] = Service, user.Id, teamID, scopes
		authn, err := integrations.SaveAuthentication(tx, p.deps.SecretKey, data)
		if err != nil {
			return err
		}
		rec, err := records.NewIn(tx, integrations.Collection)
		if err != nil {
			return err
		}
		rec.Load(map[string]any{
			"service": Service, "type": policy.IntegrationTypeLinkedAccount, "userId": user.Id, "teamId": teamID,
			"authenticationId": authn.Id,
			"settings":         map[string]any{"figma": settings{Account: account{ID: m.ID, Name: m.Handle, Email: m.Email, AvatarURL: m.ImgURL}}},
		})
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{Name: "create"})).Save(rec); err != nil {
			return err
		}
		if m.ImgURL == "" {
			return nil
		}

		// The avatar copy is optional, so failing to queue it does not undo
		// the link, as the Node server schedules it after the commit. Figma
		// serves avatars to anyone, so the copy goes without the token
		// (no TokenDomain).
		if err := p.deps.Jobs.Enqueue(tx, integrations.UploadLogoTask, integrations.LogoProps{
			IntegrationID: rec.Id, LogoURL: m.ImgURL, SettingsPath: []string{"figma", "account", "avatarUrl"},
		}); err != nil {
			tx.Logger().Warn("Failed to queue the Figma account avatar copy", "integrationId", rec.Id, "error", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return settingsPath, nil
}
