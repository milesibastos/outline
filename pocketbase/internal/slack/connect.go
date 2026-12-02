package slack

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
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

// connect is GET /auth/slack.post, where Slack sends the user back after
// they allowed the Slack app: it saves the integration the state asks for
// and returns to the Slack settings page. The session is optional, as the
// user may come back on another host than their workspace's.
func (p *plugin) connect(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	code, errParam, rawState := q.Get("code"), q.Get("error"), q.Get("state")
	switch {
	case !q.Has("state"):
		return api.ValidationError("query.state: Invalid input: expected string, received undefined")
	case code == "" && errParam == "":
		return api.ValidationError("query: one of code or error is required")
	case code != "" && errParam != "":
		return api.ValidationError("query: code and error cannot both be present")
	}
	state := parseState(rawState)

	user, team := auth.CurrentUser(e)
	if user == nil {
		return p.apexRedirect(e, state)
	}
	if errParam != "" {
		return e.Redirect(http.StatusFound, settingsPath+"?error="+errParam)
	}
	if state == nil {
		return api.ValidationError("Invalid state")
	}
	if err := verifyNonce(e, state.Nonce); err != nil {
		return err
	}

	actor := policy.NewActor(user, team)
	canUpdateTeam := actor.CanTeam("update", p.deps.Auth.CloudHosted)
	switch state.Type {
	case policy.IntegrationTypePost:
		if state.CollectionID == "" {
			return api.ValidationError("collectionId is required")
		}
		if err := p.authorizeCollection(e.App, actor, state.CollectionID); err != nil {
			return err
		}
		if !canUpdateTeam {
			return api.AuthorizationError()
		}
	case policy.IntegrationTypeCommand:
		if !canUpdateTeam {
			return api.AuthorizationError()
		}
	case policy.IntegrationTypeLinkedAccount:
	default:
		return api.ValidationError("Invalid integration type")
	}

	data, err := p.oauthAccess(e.Request.Context(), code, auth.BaseURL(p.deps.Auth, e)+"/auth/slack.post")
	if err != nil {
		return err
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		integration := map[string]any{
			"service": Service, "type": state.Type, "userId": user.Id, "teamId": user.GetString("teamId"),
		}
		switch state.Type {
		case policy.IntegrationTypePost:
			integration["outlineCollectionId"] = state.CollectionID
			integration["events"] = []string{"documents.update", "documents.publish"}
			integration["settings"] = map[string]any{
				"url": data.IncomingWebhook.URL, "channel": data.IncomingWebhook.Channel, "channelId": data.IncomingWebhook.ChannelID,
			}
		case policy.IntegrationTypeCommand:
			integration["settings"] = map[string]any{"serviceTeamId": data.TeamID}
		case policy.IntegrationTypeLinkedAccount:
			integration["settings"] = map[string]any{"slack": map[string]any{"serviceUserId": data.UserID, "serviceTeamId": data.TeamID}}
		}

		// A linked account has no workspace token to keep.
		if state.Type != policy.IntegrationTypeLinkedAccount {
			authentication, err := p.saveAuthentication(tx, user, data)
			if err != nil {
				return err
			}
			integration["authenticationId"] = authentication.Id
		}
		rec, err := records.NewIn(tx, "integrations")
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

// saveAuthentication stores the workspace's Slack token, encrypted as
// IntegrationAuthentication's @Encrypted token column.
func (p *plugin) saveAuthentication(tx core.App, user *core.Record, data *oauthAccess) (*core.Record, error) {
	token, err := vault.Encrypt(p.deps.SecretKey, data.AccessToken)
	if err != nil {
		return nil, err
	}
	rec, err := records.NewIn(tx, "authentications")
	if err != nil {
		return nil, err
	}
	rec.Load(map[string]any{
		"service": Service, "userId": user.Id, "teamId": user.GetString("teamId"),
		"token": token, "scopes": strings.Split(data.Scope, ","),
	})
	return rec, tx.Save(rec)
}

// authenticationToken decrypts the token of an IntegrationAuthentication.
func authenticationToken(app core.App, secretKey, id string) (string, error) {
	rec, err := app.FindRecordById("authentications", id)
	if err != nil {
		return "", err
	}
	var token string
	err = vault.Decrypt(secretKey, rec.GetString("token"), &token)
	return token, err
}

// authorizeCollection is Collection.findByPk(id, { userId }) followed by
// authorize(user, "read", collection).
func (p *plugin) authorizeCollection(app core.App, actor *policy.Actor, id string) error {
	rec, err := records.FindByPk(app, "collections", id, false)
	if err != nil {
		return err
	}
	if rec == nil {
		return api.AuthorizationError()
	}
	c, err := policy.LoadCollection(app, actor, rec)
	if err != nil {
		return err
	}
	if !policy.CanCollection(actor, "read", c) {
		return api.AuthorizationError()
	}
	return nil
}

// parseState is SlackUtils.parseState: nil when the state is not JSON.
func parseState(raw string) *oauthState {
	var s oauthState
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil
	}
	return &s
}

// apexRedirect is apexAuthRedirect for a request without a session: Slack
// returns to the URL setting's host, so the user is sent on to their
// workspace's host, where their session cookie is, to finish there.
func (p *plugin) apexRedirect(e *core.RequestEvent, state *oauthState) error {
	failed := func() error {
		return e.Redirect(http.StatusFound, settingsPath+"?error=unauthenticated")
	}
	if state == nil || state.TeamID == "" {
		return failed()
	}
	team, err := auth.LiveRecord(e.App, "teams", state.TeamID)
	if err != nil {
		e.App.Logger().Error("Error fetching team", "error", err)
		return failed()
	}
	if team == nil {
		return failed()
	}
	base := auth.BaseDomain(p.deps.Auth)
	if sub, ok := strings.CutSuffix(auth.RequestHost(e), "."+base); ok && base != "" && sub == team.GetString("subdomain") {
		return e.Redirect(http.StatusFound, "/")
	}
	return api.RedirectOnClient(e, auth.TeamURL(p.deps.Auth, team)+"/auth/slack.post?"+e.Request.URL.RawQuery)
}

// verifyNonce is verifyOAuthStateNonce: the nonce in the state must match
// the one-time cookie the web app set when it started the flow, which is
// cleared.
func verifyNonce(e *core.RequestEvent, stateNonce string) error {
	cookie, _ := e.Request.Cookie(nonceCookie)
	e.SetCookie(&http.Cookie{
		Name: nonceCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	mismatch := func(msg string) error {
		return &api.Error{Status: http.StatusBadRequest, ID: "state_mismatch", Message: msg}
	}
	switch {
	case cookie == nil || cookie.Value == "":
		return mismatch("OAuth state cookie was missing")
	case stateNonce == "":
		return mismatch("State returned in OAuth flow was missing")
	case subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(stateNonce)) != 1:
		return mismatch("State returned in OAuth flow did not match")
	}
	return nil
}
