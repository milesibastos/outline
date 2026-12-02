package gitea

import (
	"net/url"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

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
	se.Router.GET(callbackPath, integrations.OAuthCallback(p.deps, "Gitea", settingsPath, nonceCookie, p.install)).
		Bind(auth.PluginCallback(p.deps.Auth, callbackPath, settingsPath, validateCallback)...)
}

// readConnect is GiteaConnectSchema: an https URL and the instance's OAuth
// app, trimmed.
func readConnect(b api.Body) (instance, clientID, clientSecret string, err error) {
	raw, ok, err := api.Get[string](b, "url")
	switch {
	case err != nil || !ok:
		return "", "", "", api.ValidationError("body.url: Invalid input: expected string, received undefined")
	case !api.IsURL(raw):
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

	// The instance's origin and path, without a trailing slash.
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", "", api.ValidationError("body.url: Invalid URL")
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.EscapedPath(), "/"), creds[0], creds[1], nil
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
		var stale []string
		err := tx.DB().Select("id").From(integrations.AuthenticationsCollection).Where(integrations.Pending(Service, user.Id, teamID)).Column(&stale)
		if err != nil {
			return err
		}
		if len(stale) > 0 {
			ids := make([]any, len(stale))
			for i, id := range stale {
				ids[i] = id
			}
			where := dbx.And(dbx.HashExp{"service": Service, "teamId": teamID}, dbx.In("authenticationId", ids...))
			if _, err := tx.DB().Delete(integrations.Collection, where).Execute(); err != nil {
				return err
			}
			if _, err := tx.DB().Delete(integrations.AuthenticationsCollection, dbx.In("id", ids...)).Execute(); err != nil {
				return err
			}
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

// validateCallback is GiteaCallbackSchema.
func validateCallback(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	switch {
	case !q.Has("state"):
		return api.ValidationError("query.state: Invalid input: expected string, received undefined")
	case q.Get("code") == "" && q.Get("error") == "":
		return api.ValidationError("query: one of code or error is required")
	}
	return e.Next()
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
	})
	if err != nil {
		return "", err
	}
	var me user
	if _, err := p.get(r.Ctx, instance, token.AccessToken, "/user", &me); err != nil {
		return "", err
	}

	err = app.RunInTransaction(func(tx core.App) error {
		columns := token.Columns()
		columns["scopes"] = scopes
		if err := integrations.UpdateAuthentication(tx, p.deps.SecretKey, pendingAuthn, columns); err != nil {
			return err
		}
		existing, err := findOne(tx, teamID, dbx.And(
			dbx.NewExp("json_extract([[settings]], '$.gitea.url') = {:instance}", dbx.Params{"instance": instance}),
			dbx.NewExp("json_extract([[settings]], '$.gitea.installation.id') IS NOT NULL"),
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
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "create"}), integration); err != nil {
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
