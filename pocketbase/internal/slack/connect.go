package slack

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// nonceCookie holds the nonce the web app put in the OAuth state
// (SlackOAuthNonceCookie).
const nonceCookie = "slackOAuthNonce"

// oauthState is OAuthState in plugins/slack/shared/SlackUtils.ts.
type oauthState struct {
	TeamID       string `json:"teamId"`
	Type         string `json:"type"`
	Nonce        string `json:"nonce"`
	CollectionID string `json:"collectionId"`
}

// settingsPath is SlackUtils.url, the Slack settings page.
const settingsPath = "/settings/integrations/slack"

// bindConnect binds GET /auth/slack.post. The session is optional, as Slack
// may send the user back to another host than their workspace's: the user
// is then sent on to their workspace (apexAuthRedirect).
func (p *plugin) bindConnect(se *core.ServeEvent) {
	se.Router.GET("/auth/slack.post", p.connect).Bind(auth.PluginCallback(p.deps.Auth, "/auth/slack.post", settingsPath, validateConnect)...)
}

// validateConnect is SlackPostSchema.
func validateConnect(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	if !q.Has("state") {
		return api.ValidationError("query.state: Invalid input: expected string, received undefined")
	}
	if err := auth.CheckCodeOrError(q); err != nil {
		return err
	}
	return e.Next()
}

// connect is where Slack sends the user back after they allowed the Slack
// app: it saves the integration the state asks for and returns to the Slack
// settings page.
func (p *plugin) connect(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	if errParam := q.Get("error"); errParam != "" {
		return e.Redirect(http.StatusFound, settingsPath+"?error="+url.QueryEscape(errParam))
	}
	state := auth.ParseOAuthState[oauthState](q.Get("state"))
	if state == nil {
		return api.ValidationError("Invalid state")
	}
	if err := auth.VerifyOAuthStateNonce(e, p.deps.Auth, nonceCookie, state.Nonce); err != nil {
		return err
	}

	r := service.NewRequest(e, p.deps)

	// The state may name the collection by its slug, so the loaded
	// collection's id is the one saved.
	collectionID := ""
	switch state.Type {
	case policy.IntegrationTypePost:
		if state.CollectionID == "" {
			return api.ValidationError("collectionId is required")
		}
		c, err := collections.Load(r, e.App, state.CollectionID, "read", false)
		if err != nil {
			return err
		}
		collectionID = c.Id
	case policy.IntegrationTypeCommand, policy.IntegrationTypeLinkedAccount:
	default:
		return api.ValidationError("Invalid integration type")
	}
	// Connecting the workspace needs a team admin; anyone may link their own account.
	if state.Type != policy.IntegrationTypeLinkedAccount && !r.Actor.CanTeam("update", p.deps.Auth.CloudHosted) {
		return api.AuthorizationError()
	}

	data, err := p.oauthAccess(e.Request.Context(), q.Get("code"), auth.BaseURL(p.deps.Auth, e)+"/auth/slack.post")
	if err != nil {
		return err
	}
	user, teamID := r.Actor.User, r.Actor.TeamID()
	integration := map[string]any{"service": Service, "type": state.Type, "userId": user.Id, "teamId": teamID}
	switch state.Type {
	case policy.IntegrationTypePost:
		integration["outlineCollectionId"] = collectionID
		integration["events"] = []string{"documents.update", "documents.publish"}
		integration["settings"] = map[string]any{
			"url": data.IncomingWebhook.URL, "channel": data.IncomingWebhook.Channel, "channelId": data.IncomingWebhook.ChannelID,
		}
	case policy.IntegrationTypeCommand:
		integration["settings"] = map[string]any{"serviceTeamId": data.TeamID}
	case policy.IntegrationTypeLinkedAccount:
		integration["settings"] = map[string]any{"slack": map[string]any{"serviceUserId": data.UserID, "serviceTeamId": data.TeamID}}
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		// A linked account has no workspace token to keep.
		if state.Type != policy.IntegrationTypeLinkedAccount {
			authn, err := integrations.SaveAuthentication(tx, p.deps.SecretKey, map[string]any{
				"service": Service, "userId": user.Id, "teamId": teamID, "scopes": strings.Split(data.Scope, ","),
				"token": data.AccessToken,
			})
			if err != nil {
				return err
			}
			integration["authenticationId"] = authn.Id
		}
		rec, err := records.NewIn(tx, integrations.Collection)
		if err != nil {
			return err
		}
		rec.Load(integration)
		return tx.Save(rec)
	})
	if err != nil {
		return err
	}
	return e.Redirect(http.StatusFound, settingsPath)
}
