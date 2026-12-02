package gitlab

import (
	"cmp"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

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
	service.Bind(se.Router, p.deps, []service.Route{{Name: "gitlab.connect", Fn: p.connect}})
	se.Router.GET(callbackPath, p.callback).Bind(auth.PluginCallback(p.deps.Auth, callbackPath, settingsPath, validateCallback)...)
	se.Router.POST("/api/gitlab.webhooks", p.receiveWebhook).Bind(
		api.Envelope(),
		integrations.ValidateWebhook(integrations.WebhookCheck{
			SecretKey: p.webhookSecret,
			Signature: func(e *core.RequestEvent) string { return e.Request.Header.Get("X-Gitlab-Token") },
			Plain:     true,
		}),
	)
}

// pendingAuthentication is the user's IntegrationAuthentication that
// gitlab.connect left for a self-hosted instance, with the instance's OAuth
// app and no token yet, or nil.
func pendingAuthentication(app core.App, userID, teamID string) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(integrations.AuthenticationsCollection).
		AndWhere(dbx.HashExp{"service": Service, "userId": userID, "teamId": teamID, "token": ""}).
		Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// findIntegration is the team's GitLab integration that matches where, or
// nil.
func findIntegration(app core.App, teamID string, where dbx.Expression) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(integrations.Collection).
		AndWhere(dbx.HashExp{"service": Service, "teamId": teamID, "deletedAt": ""}).
		AndWhere(where).
		Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// connect is gitlab.connect: it starts the OAuth flow, on gitlab.com or on
// a self-hosted instance with its own OAuth app, whose credentials wait in
// a pending authentication for the callback.
func (p *Plugin) connect(r *service.Request, b api.Body) error {
	var in struct{ url, clientID, clientSecret string }
	for key, dest := range map[string]*string{"url": &in.url, "clientId": &in.clientID, "clientSecret": &in.clientSecret} {
		v, _, err := api.Get[string](b, key)
		if err != nil {
			return api.ValidationError("body.%s: Invalid input: expected string", key)
		}
		*dest = v
	}
	if in.url != "" {
		if !api.IsURL(in.url) {
			return api.ValidationError("body.url: Invalid URL")
		}
		if !strings.HasPrefix(in.url, "https://") {
			return api.ValidationError(`body.url: Invalid string: must start with "https://"`)
		}
	}
	all := in.url != "" && in.clientID != "" && in.clientSecret != ""
	if !all && (in.url != "" || in.clientID != "" || in.clientSecret != "") {
		return api.ValidationError("body: Either all of url, clientId, and clientSecret must be provided, or none of them.")
	}
	if !policy.CanCreateIntegration(r.Actor) {
		return api.AuthorizationError()
	}
	instance := strings.TrimRight(in.url, "/")
	if instance != "" {
		if err := fetch.CheckURL(r.Ctx, instance, p.deps.Auth.CloudHosted); err != nil {
			return api.InvalidRequestError(err.Error())
		}
	}

	user, teamID := r.Actor.User, r.Actor.TeamID()
	if all {
		err := r.E.App.RunInTransaction(func(tx core.App) error {
			// Stale pending authentications of the user go.
			if _, err := tx.DB().Delete(integrations.AuthenticationsCollection, dbx.HashExp{"service": Service, "userId": user.Id, "teamId": teamID, "token": ""}).Execute(); err != nil {
				return err
			}
			existing, err := findIntegration(tx, teamID, dbx.NewExp("json_extract([[settings]], '$.gitlab.url') = {:url}", dbx.Params{"url": instance}))
			if err != nil {
				return err
			}
			var authn *core.Record
			if existing != nil {
				authn, err = tx.FindRecordById(integrations.AuthenticationsCollection, existing.GetString("authenticationId"))
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			if authn != nil {
				// The callback takes it as pending again.
				return integrations.UpdateAuthentication(tx, p.deps.SecretKey, authn, map[string]any{
					"clientId": in.clientID, "clientSecret": in.clientSecret, "token": "", "refreshToken": "",
				})
			}
			authn, err = integrations.SaveAuthentication(tx, p.deps.SecretKey, map[string]any{
				"service": Service, "userId": user.Id, "teamId": teamID, "clientId": in.clientID, "clientSecret": in.clientSecret,
			})
			if err != nil {
				return err
			}
			if existing == nil {
				if existing, err = records.NewIn(tx, integrations.Collection); err != nil {
					return err
				}
				existing.Load(map[string]any{
					"service": Service, "type": policy.IntegrationTypeEmbed, "userId": user.Id, "teamId": teamID,
					"settings": map[string]any{"gitlab": settings{URL: instance}},
				})
			}
			existing.Set("authenticationId", authn.Id)
			return tx.Save(existing)
		})
		if err != nil {
			return err
		}
	}

	nonce := auth.GenerateOAuthStateNonce(r.E, p.deps.Auth, nonceCookie)
	redirect := authURL(oauthState{TeamID: teamID, Nonce: nonce}, p.deps.Auth.URL, instance, cmp.Or(in.clientID, p.cfg.ClientID))
	return api.OK(r.E, map[string]any{"data": map[string]any{"redirectUrl": redirect}})
}

// validateCallback is GitLabCallbackSchema.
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

// callback is where GitLab sends the admin back: it stores the token and
// the GitLab account as an embed integration, completing the one
// gitlab.connect made for a self-hosted instance, and returns to the
// GitLab settings page. Failures past the checks land there with
// error=unauthenticated.
func (p *Plugin) callback(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	if errParam := q.Get("error"); errParam != "" {
		return e.Redirect(http.StatusFound, errorURL(errParam))
	}
	state := auth.ParseOAuthState[oauthState](q.Get("state"))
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
	to, err := p.install(r, q.Get("code"))
	if err != nil {
		e.App.Logger().Error("Encountered error during Gitlab OAuth callback", "error", err)
		to = errorURL("unauthenticated")
	}
	return e.Redirect(http.StatusFound, to)
}

// install exchanges the code and saves the integration, returning where to
// send the user.
func (p *Plugin) install(r *service.Request, code string) (string, error) {
	app, user, teamID := r.E.App, r.Actor.User, r.Actor.TeamID()
	pending, err := pendingAuthentication(app, user.Id, teamID)
	if err != nil {
		return "", err
	}

	// The instance of a pending authentication is that of the integration
	// gitlab.connect linked it to.
	var (
		existing *core.Record
		instance string
		creds    = &integrations.Authentication{}
	)
	if pending != nil {
		if existing, err = findIntegration(app, teamID, dbx.HashExp{"authenticationId": pending.Id}); err != nil {
			return "", err
		}
		if existing != nil {
			instance = instanceURL(existing)
		}
		if creds, err = integrations.LoadAuthentication(pending, p.deps.SecretKey); err != nil {
			return "", err
		}
	}

	// The calls to GitLab happen outside the transaction, which would
	// otherwise hold SQLite's only writer while they wait.
	ctx := r.Ctx
	token, err := p.gl.requestToken(ctx, instance, map[string]string{
		"code":          code,
		"client_id":     cmp.Or(creds.ClientID, p.cfg.ClientID),
		"client_secret": cmp.Or(creds.ClientSecret, p.cfg.ClientSecret),
		"grant_type":    "authorization_code",
		"redirect_uri":  p.deps.Auth.URL + callbackPath,
	})
	if err != nil {
		return "", err
	}
	glu, err := p.gl.currentUser(ctx, instance, token.AccessToken)
	if err != nil {
		return "", err
	}

	// The same GitLab account cannot be connected twice.
	where := dbx.And(dbx.NewExp("json_extract([[settings]], '$.gitlab.installation.id') = {:id}", dbx.Params{"id": glu.ID}))
	if existing != nil {
		where = dbx.And(where, dbx.Not(dbx.HashExp{"id": existing.Id}))
	}
	duplicate, err := findIntegration(app, teamID, where)
	if err != nil {
		return "", err
	}
	if duplicate != nil {
		return errorURL("duplicate_account"), nil
	}

	var expires any
	if token.ExpiresIn > 0 {
		expires, _ = types.ParseDateTime(time.Now().Add(time.Duration(token.ExpiresIn) * time.Second))
	}
	tokens := map[string]any{
		"token": token.AccessToken, "refreshToken": token.RefreshToken, "expiresAt": expires,
		"scopes": strings.Split(token.Scope, " "),
	}
	installed := map[string]any{"gitlab": settings{URL: instance, Installation: &installation{
		ID: glu.ID, Account: account{ID: glu.ID, Name: glu.Username, AvatarURL: glu.AvatarURL},
	}}}

	err = app.RunInTransaction(func(tx core.App) error {
		authn := pending
		if authn != nil {
			err = integrations.UpdateAuthentication(tx, p.deps.SecretKey, authn, tokens)
		} else {
			tokens["service"], tokens["userId"], tokens["teamId"] = Service, user.Id, teamID
			authn, err = integrations.SaveAuthentication(tx, p.deps.SecretKey, tokens)
		}
		if err != nil {
			return err
		}
		if existing != nil {
			existing.Set("settings", installed)
			return tx.Save(existing)
		}
		rec, err := records.NewIn(tx, integrations.Collection)
		if err != nil {
			return err
		}
		rec.Load(map[string]any{
			"service": Service, "type": policy.IntegrationTypeEmbed, "userId": user.Id, "teamId": teamID,
			"authenticationId": authn.Id, "settings": installed,
		})
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), rec)
	})
	if err != nil {
		return "", err
	}
	return settingsPath, nil
}
