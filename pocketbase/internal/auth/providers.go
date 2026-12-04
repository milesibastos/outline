package auth

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	pbauth "ganigeorgiev.com/pocketbase/pocketbase/tools/auth"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/inflector"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/microsoft"
)

// AccountsCollection is the PocketBase auth collection that holds sign-in
// identities. Its OAuth2 settings hold the configured providers.
const AccountsCollection = "accounts"

// providerSpec is what sign-in needs to know about one provider beyond
// PocketBase's client for it, following its plugin in the Node server.
type providerSpec struct {
	// authOptions are extra parameters for the provider's sign-in page.
	authOptions []oauth2.AuthCodeOption
	// oauthClient tells whether the plugin has an OAuthClient, which checks
	// and refreshes the tokens stored on user_authentications.
	oauthClient bool
	// refreshURL, when set, picks the token endpoint that refreshes the
	// tokens of a workspace's provider (an authentication_providers record),
	// "" for the configured one.
	refreshURL func(cfg Config, provider *core.Record) string
	// allowEmailMatch lets a sign-in the workspace's providers do not cover
	// still match an existing user by email (allowEmailMatch in the plugin).
	allowEmailMatch bool
	// configure adjusts the provider's client after it is set up from its
	// stored settings, eg to request more scopes.
	configure func(provider pbauth.Provider)
	// fetchExtra adds what the provider's user endpoint leaves out to
	// user.RawUser, from the token or further calls to the provider's API.
	fetchExtra func(provider pbauth.Provider, token *oauth2.Token, user *pbauth.AuthUser) error
	// shape fills in the provider-specific parts of a profile: the
	// provider instance id and the workspace a sign-in would create.
	shape func(p *Profile, provider pbauth.Provider, raw map[string]any, appName string) error
}

// providers are the providers whose profile is mapped to Outline's rules,
// one for each of the Node server's OAuth2 sign-in plugins. Slack, Azure and
// Discord are in their own files.
var providers = map[string]providerSpec{
	"slack":   slackSpec,
	"azure":   azureSpec,
	"discord": discordSpec,
	"google": {
		oauthClient:     true,
		allowEmailMatch: true,
		authOptions: []oauth2.AuthCodeOption{
			oauth2.AccessTypeOffline,
			oauth2.SetAuthURLParam("prompt", "select_account consent"),
		},
		shape: func(p *Profile, _ pbauth.Provider, raw map[string]any, _ string) error {
			// "hd" is the Google Workspace domain; personal accounts have none.
			hd, _ := raw["hd"].(string)
			p.ProviderID = hd
			p.Domain = hd
			p.Subdomain = slugifyDomain(hd)
			p.TeamName = inflector.UcFirst(p.Subdomain)
			p.AvatarURL = strings.Replace(p.AvatarURL, "=s96-c", "=s128-c", 1)
			return nil
		},
	},
	"oidc": {
		oauthClient: true,
		fetchExtra:  mergeIDTokenClaims,
		shape: func(p *Profile, provider pbauth.Provider, _ map[string]any, appName string) error {
			p.Domain = emailDomain(p.Email)
			if p.Domain == "" {
				return errInvalidAuthentication("A valid email was not returned in the profile, but is required.")
			}
			if p.Name == "" {
				return errInvalidAuthentication(`Neither a "preferred_username" or "name" was returned in the profile, but at least one is required.`)
			}
			authURL, err := url.Parse(provider.AuthURL())
			if err != nil {
				return err
			}
			p.ProviderID = authURL.Hostname()
			p.Subdomain = slugifyDomain(p.Domain)
			p.TeamName = appName
			if strings.HasPrefix(p.AvatarURL, "data:") {
				p.AvatarURL = ""
			}
			return nil
		},
	},
}

// ProvidersFromEnv reads provider settings from the environment variables the
// Node server uses, so an existing deployment keeps its configuration.
func ProvidersFromEnv(getenv func(string) string) []core.OAuth2ProviderConfig {
	var configs []core.OAuth2ProviderConfig

	// add adds a provider whose client id and secret are both set, with
	// settings for its other variables.
	add := func(name, id, secret string, settings func(*core.OAuth2ProviderConfig)) {
		if id == "" || secret == "" {
			return
		}
		config := core.OAuth2ProviderConfig{Name: name, ClientId: id, ClientSecret: secret}
		if settings != nil {
			settings(&config)
		}
		configs = append(configs, config)
	}

	add("google", getenv("GOOGLE_CLIENT_ID"), getenv("GOOGLE_CLIENT_SECRET"), nil)

	// SLACK_KEY and SLACK_SECRET are the older names of Slack's settings.
	add("slack", cmp.Or(getenv("SLACK_CLIENT_ID"), getenv("SLACK_KEY")), cmp.Or(getenv("SLACK_CLIENT_SECRET"), getenv("SLACK_SECRET")), nil)
	add("azure", getenv("AZURE_CLIENT_ID"), getenv("AZURE_CLIENT_SECRET"), func(c *core.OAuth2ProviderConfig) {
		// Without a tenant any Microsoft Entra ID tenant can sign in.
		if tenant := getenv("AZURE_TENANT_ID"); tenant != "" {
			endpoint := microsoft.AzureADEndpoint(tenant)
			c.AuthURL, c.TokenURL = endpoint.AuthURL, endpoint.TokenURL
		}
	})
	add("discord", getenv("DISCORD_CLIENT_ID"), getenv("DISCORD_CLIENT_SECRET"), func(c *core.OAuth2ProviderConfig) {
		if server := getenv("DISCORD_SERVER_ID"); server != "" {
			c.Extra = map[string]any{extraDiscordServer: server}
			if roles := getenv("DISCORD_SERVER_ROLES"); roles != "" {
				c.Extra[extraDiscordRoles] = roles
			}
		}
	})
	if getenv("OIDC_AUTH_URI") != "" {
		add("oidc", getenv("OIDC_CLIENT_ID"), getenv("OIDC_CLIENT_SECRET"), func(c *core.OAuth2ProviderConfig) {
			c.AuthURL = getenv("OIDC_AUTH_URI")
			c.TokenURL = getenv("OIDC_TOKEN_URI")
			c.UserInfoURL = getenv("OIDC_USERINFO_URI")
			c.DisplayName = getenv("OIDC_DISPLAY_NAME")
			for key, name := range map[string]string{extraScopes: "OIDC_SCOPES", extraUsernameClaim: "OIDC_USERNAME_CLAIM"} {
				if value := getenv(name); value != "" {
					if c.Extra == nil {
						c.Extra = map[string]any{}
					}
					c.Extra[key] = value
				}
			}
		})
	}
	return configs
}

// Keys of a provider's Extra settings read by sign-in: OIDC_SCOPES, the
// space-separated scopes to request, and OIDC_USERNAME_CLAIM, the claim that
// names the person when there is no "name".
const (
	extraScopes        = "scopes"
	extraUsernameClaim = "usernameClaim"
)

// ConfigureProviders saves provider settings on the accounts collection,
// replacing any provider with the same name. Providers set up in the
// PocketBase dashboard are kept. The collection's OAuth2 switch stays off, so
// PocketBase's own OAuth2 endpoints stay closed and sign-in goes through
// Outline's rules.
func ConfigureProviders(app core.App, configs []core.OAuth2ProviderConfig) error {
	if len(configs) == 0 {
		return nil
	}
	accounts, err := app.FindCollectionByNameOrId(AccountsCollection)
	if err != nil {
		return err
	}
	updated := append([]core.OAuth2ProviderConfig(nil), accounts.OAuth2.Providers...)
	for _, config := range configs {
		i := len(updated)
		for j, existing := range updated {
			if existing.Name == config.Name {
				i = j
			}
		}
		if i == len(updated) {
			updated = append(updated, config)
		} else {
			updated[i] = config
		}
	}
	if reflect.DeepEqual(updated, accounts.OAuth2.Providers) {
		return nil
	}
	accounts.OAuth2.Providers = updated
	return app.Save(accounts)
}

// providerFor returns an initialized client for a configured provider.
func providerFor(app core.App, name string) (pbauth.Provider, error) {
	if _, ok := providers[name]; !ok {
		return nil, errors.New("unsupported provider")
	}
	accounts, err := app.FindCachedCollectionByNameOrId(AccountsCollection)
	if err != nil {
		return nil, err
	}
	config, ok := accounts.OAuth2.GetProviderConfig(name)
	if !ok {
		return nil, errors.New("provider is not configured")
	}
	provider, err := config.InitProvider()
	if err != nil {
		return nil, err
	}
	if configure := providers[name].configure; configure != nil {
		configure(provider)
	}
	if scopes, _ := config.Extra[extraScopes].(string); strings.TrimSpace(scopes) != "" {
		provider.SetScopes(strings.Fields(scopes))
	}
	return provider, nil
}

// mergeIDTokenClaims fills in what the userinfo endpoint left out from the
// id_token, as the Node server does for providers such as ADFS whose
// userinfo holds little more than "sub". The token came straight from the
// provider's token endpoint, so its claims are read without a signature
// check, as in the Node server.
func mergeIDTokenClaims(provider pbauth.Provider, token *oauth2.Token, user *pbauth.AuthUser) error {
	claims := idTokenClaims(token)
	if claims == nil {
		return nil
	}
	if user.RawUser == nil {
		user.RawUser = map[string]any{}
	}
	keys := []string{"sub", "email", "email_verified", "locale", "preferred_username"}
	if claim, _ := provider.Extra()[extraUsernameClaim].(string); claim != "" {
		keys = append(keys, claim)
	}
	for _, key := range keys {
		if _, ok := user.RawUser[key]; !ok && claims[key] != nil {
			user.RawUser[key] = claims[key]
		}
	}

	if user.Id == "" {
		user.Id, _ = user.RawUser["sub"].(string)
	}
	if user.Username == "" {
		user.Username, _ = user.RawUser["preferred_username"].(string)
	}
	if user.Email == "" && claimTrue(user.RawUser["email_verified"]) {
		user.Email, _ = user.RawUser["email"].(string)
	}
	return nil
}

// claimTrue reads a boolean claim, which some providers send as a string.
func claimTrue(v any) bool {
	return v == true || v == "true"
}

// idTokenClaims returns the claims of the token's id_token, or nil when it
// has none.
func idTokenClaims(token *oauth2.Token) jwt.MapClaims {
	idToken, _ := token.Extra("id_token").(string)
	if idToken == "" {
		return nil
	}
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(idToken, claims); err != nil {
		return nil
	}
	return claims
}

// profileFrom maps a PocketBase OAuth2 user to Outline's sign-in profile.
func profileFrom(name string, provider pbauth.Provider, user *pbauth.AuthUser, appName string) (Profile, error) {
	raw := user.RawUser

	// PocketBase only fills Email when the provider verified it.
	email := user.Email
	verified := email != ""
	if email == "" {
		email, _ = raw["email"].(string)
	}

	p := Profile{
		Provider:            name,
		ProviderDisplayName: provider.DisplayName(),
		Subject:             user.Id,
		Email:               strings.TrimSpace(email),
		EmailVerified:       verified,
		Name:                user.Name,
		AvatarURL:           user.AvatarURL,
		AccessToken:         user.AccessToken,
		RefreshToken:        user.RefreshToken,
		Expiry:              user.Expiry.Time(),
		Scopes:              provider.Scopes(),
	}
	if p.Name == "" {
		p.Name = user.Username
		if claim, _ := provider.Extra()[extraUsernameClaim].(string); claim != "" {
			p.Name, _ = raw[claim].(string)
		}
	}
	if p.Name == "" {
		p.Name, _ = raw["username"].(string)
	}

	// Outline stores languages as eg "en_US"; a bare "en" is left for the
	// workspace default.
	if locale, _ := raw["locale"].(string); len(locale) == 5 {
		p.Language = strings.ReplaceAll(locale, "-", "_")
	}
	if p.Subject == "" {
		return p, errInvalidAuthentication("The provider did not return a user id")
	}
	if err := providers[name].shape(&p, provider, raw, appName); err != nil {
		return p, err
	}
	if p.Name == "" {
		p.Name = p.Email
	}
	return p, nil
}

// getJSON GETs url from a provider's API with the person's token.
func getJSON(provider pbauth.Provider, token *oauth2.Token, url string, v any) error {
	req, err := http.NewRequestWithContext(provider.Context(), http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := provider.Client(token).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 400 {
		return fmt.Errorf("GET %s (%d): %s", url, res.StatusCode, body)
	}
	return json.Unmarshal(body, v)
}
