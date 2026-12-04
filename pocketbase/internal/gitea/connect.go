package gitea

import (
	"errors"
	"net/url"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

func (p *Plugin) bindRoutes(se *core.ServeEvent) {
	service.Bind(se.Router, p.deps, []service.Route{{Name: "gitea.connect", Fn: p.connect}})
	se.Router.GET(callbackPath, integrations.OAuthCallback(p.deps, integrations.Callback{
		Name: "Gitea", ErrorURL: integrations.SettingsErrors(settingsPath), NonceCookie: nonceCookie,
		Authorize: policy.CanCreateIntegration, FailureReason: "unauthenticated", Install: p.install,
	})).
		Bind(auth.PluginCallback(p.deps.Auth, callbackPath, integrations.SettingsError(settingsPath, "unauthenticated"), integrations.ValidateCallback)...)
}

// readConnect is GiteaConnectSchema: an https URL and the instance's OAuth
// app, trimmed.
func readConnect(b api.Body) (instance, clientID, clientSecret string, err error) {
	raw, ok, err := api.Get[string](b, "url")
	if err != nil || !ok {
		return "", "", "", api.ValidationError("body.url: Invalid input: expected string, received undefined")
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil || !api.IsURL(raw):
		return "", "", "", api.ValidationError("body.url: Invalid URL")
	case !strings.HasPrefix(raw, "https://"):
		return "", "", "", api.ValidationError(`body.url: Invalid string: must start with "https://"`)
	}
	creds := make([]string, 2)
	for i, key := range []string{"clientId", "clientSecret"} {
		v, ok, err := api.Get[string](b, key)
		if err != nil || !ok {
			return "", "", "", api.ValidationError("body.%s: Invalid input: expected string, received undefined", key)
		}
		if creds[i] = strings.TrimSpace(v); creds[i] == "" {
			return "", "", "", api.ValidationError("body.%s: Too small: expected string to have >=1 characters", key)
		}
	}

	// The instance's origin and path, normalized as Node's URL does, without
	// a trailing slash.
	return strings.TrimRight(u.Scheme+"://"+hostOf(u)+cleanPath(u), "/"), creds[0], creds[1], nil
}

// connect is gitea.connect: it starts the OAuth flow with the instance's
// OAuth app, whose credentials wait in a pending authentication, linked to
// a pending integration with the instance's URL, for the callback. The
// user's earlier attempts go. A connected integration with the same URL
// keeps working until the callback succeeds.
func (p *Plugin) connect(r *service.Request, b api.Body) error {
	instance, clientID, clientSecret, err := readConnect(b)
	if err != nil {
		return err
	}
	if !policy.CanCreateIntegration(r.Actor) {
		return api.AuthorizationError()
	}
	if err := fetch.CheckURL(r.Ctx, instance, p.deps.Auth.CloudHosted); err != nil {
		return api.InvalidRequestError(err.Error())
	}

	user, teamID := r.Actor.User, r.Actor.TeamID()
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		// Integrations go before their authentications, which they reference.
		_, err := tx.DB().Delete(integrations.Collection, dbx.And(
			dbx.HashExp{"service": Service, "teamId": teamID},
			dbx.NewExp("[[authenticationId]] IN (SELECT [[id]] FROM {{"+integrations.AuthenticationsCollection+"}} WHERE [[service]] = {:service} AND [[userId]] = {:user} AND [[teamId]] = {:team} AND [[token]] = '')",
				dbx.Params{"service": Service, "user": user.Id, "team": teamID}),
		)).Execute()
		if err != nil {
			return err
		}
		if _, err := tx.DB().Delete(integrations.AuthenticationsCollection, integrations.Pending(Service, user.Id, teamID)).Execute(); err != nil {
			return err
		}
		authn, err := integrations.SaveAuthentication(tx, p.deps.SecretKey, map[string]any{
			"service": Service, "userId": user.Id, "teamId": teamID, "clientId": clientID, "clientSecret": clientSecret,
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
			"authenticationId": authn.Id, "settings": map[string]any{"gitea": settings{URL: instance}},
		})
		return tx.Save(rec)
	})
	if err != nil {
		return err
	}

	nonce := auth.GenerateOAuthStateNonce(r.E, p.deps.Auth, nonceCookie)
	redirect := authURL(oauthState{TeamID: teamID, Nonce: nonce}, p.deps.Auth.URL, instance, clientID)
	return api.OK(r.E, map[string]any{"data": map[string]any{"redirectUrl": redirect}})
}

// install is the end of gitea.callback: it completes the user's pending
// connection with the token and the Gitea account, or sends them back with
// error=unauthenticated when there is none. Reconnecting an
// instance moves the new authentication to its connected integration and
// drops the pending one and the old authentication.
func (p *Plugin) install(r *service.Request, code string) (string, error) {
	app, admin, teamID := r.E.App, r.Actor.User, r.Actor.TeamID()
	unauthenticated := integrations.SettingsError(settingsPath, "unauthenticated")
	pendingAuthn, err := integrations.PendingAuthentication(app, Service, admin.Id, teamID)
	if err != nil || pendingAuthn == nil || code == "" {
		return unauthenticated, err
	}
	pending, err := findOne(app, teamID, dbx.HashExp{"authenticationId": pendingAuthn.Id})
	if err != nil || pending == nil {
		return unauthenticated, err
	}
	instance := settingsOf(pending).URL
	creds, err := integrations.LoadAuthentication(pendingAuthn, p.deps.SecretKey)
	if err != nil || instance == "" || creds.ClientID == "" || creds.ClientSecret == "" {
		return unauthenticated, err
	}

	// The calls to Gitea happen outside the transaction, which would
	// otherwise hold SQLite's only writer while they wait.
	token, err := p.api.RequestToken(r.Ctx, instance+"/login/oauth/access_token", map[string]string{
		"code":          code,
		"client_id":     creds.ClientID,
		"client_secret": creds.ClientSecret,
		"grant_type":    "authorization_code",
		"redirect_uri":  p.deps.Auth.URL + callbackPath,
	}, nil)
	if err != nil {
		return "", err
	}
	var me user
	if _, err := p.get(r.Ctx, instance, token.AccessToken, "/user", &me); err != nil {
		return "", err
	}

	// UserSchema requires the account, which the installation records.
	if me.ID == 0 || me.Login == "" {
		return "", errors.New("Gitea answered /user without an account")
	}

	err = app.RunInTransaction(func(tx core.App) error {
		columns := token.Columns()
		columns["scopes"] = scopes
		if err := integrations.UpdateAuthentication(tx, p.deps.SecretKey, pendingAuthn, columns); err != nil {
			return err
		}
		// A concurrent callback of the same pending connection may have
		// installed it already, which is then not another integration.
		existing, err := findOne(tx, teamID, dbx.And(
			dbx.NewExp("json_extract([[settings]], '$.gitea.url') = {:instance}", dbx.Params{"instance": instance}),
			installed,
			dbx.Not(dbx.HashExp{"id": pending.Id}),
		))
		if err != nil {
			return err
		}
		integration, previous := pending, ""
		if existing != nil {
			if err := tx.Delete(pending); err != nil {
				return err
			}
			integration, previous = existing, existing.GetString("authenticationId")
		}
		integration.Set("authenticationId", pendingAuthn.Id)
		integration.Set("settings", map[string]any{"gitea": settings{URL: instance, Installation: &installation{
			ID: me.ID, Account: account{ID: me.ID, Name: me.Login, AvatarURL: me.AvatarURL},
		}}})

		// The integration is usable only once authorized, so it is created
		// now as far as the processors know.
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{Name: "create"})).Save(integration); err != nil {
			return err
		}
		if previous == "" {
			return nil
		}
		_, err = tx.DB().Delete(integrations.AuthenticationsCollection, dbx.HashExp{"id": previous}).Execute()
		return err
	})
	if err != nil {
		return "", err
	}
	return settingsPath, nil
}
