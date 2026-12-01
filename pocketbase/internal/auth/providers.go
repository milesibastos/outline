package auth

import (
	"errors"
	"net/url"
	"reflect"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pocketbase/pocketbase/core"
	pbauth "github.com/pocketbase/pocketbase/tools/auth"
	"github.com/pocketbase/pocketbase/tools/inflector"
	"golang.org/x/oauth2"
)

// AccountsCollection is the PocketBase auth collection that holds sign-in
// identities. Its OAuth2 settings hold the configured providers.
const AccountsCollection = "accounts"

// providerSpec is what sign-in needs to know about one provider beyond
// PocketBase's client for it, following its plugin in the Node server.
type providerSpec struct {
	// authOptions are extra parameters for the provider's sign-in page.
	authOptions []oauth2.AuthCodeOption
	// allowEmailMatch lets a sign-in the workspace's providers do not cover
	// still match an existing user by email (allowEmailMatch in the plugin).
	allowEmailMatch bool
	// shape fills in the provider-specific parts of a profile: the
	// provider instance id and the workspace a sign-in would create.
	shape func(p *Profile, provider pbauth.Provider, raw map[string]any, appName string) error
}

// providers are the providers whose profile is mapped to Outline's rules.
// More of Outline's plugins (Slack, Azure, Discord, GitLab, ...) can be added
// here; PocketBase already has clients for most of them.
var providers = map[string]providerSpec{
	"google": {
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
		shape: func(p *Profile, provider pbauth.Provider, _ map[string]any, appName string) error {
			at := strings.LastIndex(p.Email, "@")
			if at <= 0 || at == len(p.Email)-1 {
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
			p.Domain = p.Email[at+1:]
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
	if id, secret := getenv("GOOGLE_CLIENT_ID"), getenv("GOOGLE_CLIENT_SECRET"); id != "" && secret != "" {
		configs = append(configs, core.OAuth2ProviderConfig{
			Name:         "google",
			ClientId:     id,
			ClientSecret: secret,
		})
	}
	if id, secret := getenv("OIDC_CLIENT_ID"), getenv("OIDC_CLIENT_SECRET"); id != "" && secret != "" && getenv("OIDC_AUTH_URI") != "" {
		var extra map[string]any
		for key, name := range map[string]string{extraScopes: "OIDC_SCOPES", extraUsernameClaim: "OIDC_USERNAME_CLAIM"} {
			if value := getenv(name); value != "" {
				if extra == nil {
					extra = map[string]any{}
				}
				extra[key] = value
			}
		}
		configs = append(configs, core.OAuth2ProviderConfig{
			Name:         "oidc",
			ClientId:     id,
			ClientSecret: secret,
			AuthURL:      getenv("OIDC_AUTH_URI"),
			TokenURL:     getenv("OIDC_TOKEN_URI"),
			UserInfoURL:  getenv("OIDC_USERINFO_URI"),
			DisplayName:  getenv("OIDC_DISPLAY_NAME"),
			Extra:        extra,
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
func mergeIDTokenClaims(provider pbauth.Provider, user *pbauth.AuthUser, token *oauth2.Token) {
	idToken, _ := token.Extra("id_token").(string)
	if idToken == "" {
		return
	}
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(idToken, claims); err != nil {
		return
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
	if verified := user.RawUser["email_verified"]; user.Email == "" && (verified == true || verified == "true") {
		user.Email, _ = user.RawUser["email"].(string)
	}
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
