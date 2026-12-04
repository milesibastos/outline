package auth

import (
	"context"
	"encoding/json"
	"errors"

	pbauth "ganigeorgiev.com/pocketbase/pocketbase/tools/auth"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"golang.org/x/oauth2"
)

// Sign in with Slack, a port of plugins/slack/server/auth/slack.ts. It uses
// Slack's identity scopes, as passport-slack-oauth2 does. PocketBase has no
// Slack client, so one is registered here.
func init() {
	pbauth.Providers["slack"] = func() pbauth.Provider { return newSlackProvider() }
}

var slackSpec = providerSpec{
	shape: func(p *Profile, _ pbauth.Provider, raw map[string]any, _ string) error {
		team, _ := raw["team"].(map[string]any)
		p.ProviderID, _ = team["id"].(string)
		p.TeamName, _ = team["name"].(string)
		p.Subdomain, _ = team["domain"].(string)
		p.TeamAvatarURL, _ = team["image_230"].(string)
		p.Domain = emailDomain(p.Email)

		// The identity.team and identity.email scopes are requested, so a
		// profile without them is refused, as in the plugin.
		if p.ProviderID == "" || p.Domain == "" {
			return errInvalidAuthentication("Slack did not return the workspace and email, but they are required.")
		}
		return nil
	},
}

type slackProvider struct {
	pbauth.BaseProvider
}

func newSlackProvider() *slackProvider {
	p := &slackProvider{}
	p.SetContext(context.Background())
	p.SetDisplayName("Slack")
	p.SetScopes([]string{"identity.email", "identity.basic", "identity.avatar", "identity.team"})
	p.SetAuthURL("https://slack.com/oauth/authorize")
	p.SetTokenURL("https://slack.com/api/oauth.access")
	p.SetUserInfoURL("https://slack.com/api/users.identity")
	return p
}

// FetchAuthUser reads users.identity, which holds the person and their Slack
// workspace.
func (p *slackProvider) FetchAuthUser(token *oauth2.Token) (*pbauth.AuthUser, error) {
	data, err := p.FetchRawUserInfo(token)
	if err != nil {
		return nil, err
	}
	raw := map[string]any{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	var identity struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		User  struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Email    string `json:"email"`
			Image192 string `json:"image_192"`
		} `json:"user"`
	}
	if err := json.Unmarshal(data, &identity); err != nil {
		return nil, err
	}
	if !identity.OK {
		return nil, errors.New("slack users.identity: " + identity.Error)
	}
	user := &pbauth.AuthUser{
		Id:   identity.User.ID,
		Name: identity.User.Name,
		// Slack only returns confirmed workspace email addresses.
		Email:        identity.User.Email,
		AvatarURL:    identity.User.Image192,
		RawUser:      raw,
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
	}
	user.Expiry, _ = types.ParseDateTime(token.Expiry)
	return user, nil
}
