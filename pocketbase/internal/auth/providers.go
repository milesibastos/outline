package auth

import (
	"errors"
	"net/url"
	"strings"
	"unicode"

	"github.com/pocketbase/pocketbase/core"
	pbauth "github.com/pocketbase/pocketbase/tools/auth"
)

// AccountsCollection is the PocketBase auth collection that holds sign-in
// identities. Its OAuth2 settings hold the configured providers.
const AccountsCollection = "accounts"

// supportedProviders are the providers whose profile is mapped to Outline's
// rules. More of Outline's plugins (Slack, Azure, Discord, GitLab, ...) can be
// added here; PocketBase already has clients for most of them.
var supportedProviders = map[string]bool{"google": true, "oidc": true}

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
		configs = append(configs, core.OAuth2ProviderConfig{
			Name:         "oidc",
			ClientId:     id,
			ClientSecret: secret,
			AuthURL:      getenv("OIDC_AUTH_URI"),
			TokenURL:     getenv("OIDC_TOKEN_URI"),
			UserInfoURL:  getenv("OIDC_USERINFO_URI"),
			DisplayName:  getenv("OIDC_DISPLAY_NAME"),
		})
	}
	return configs
}

// ConfigureProviders saves provider settings on the accounts collection,
// replacing any provider with the same name. Providers set up in the
// PocketBase dashboard are kept.
func ConfigureProviders(app core.App, configs []core.OAuth2ProviderConfig) error {
	if len(configs) == 0 {
		return nil
	}
	accounts, err := app.FindCollectionByNameOrId(AccountsCollection)
	if err != nil {
		return err
	}
	for _, config := range configs {
		replaced := false
		for i, existing := range accounts.OAuth2.Providers {
			if existing.Name == config.Name {
				accounts.OAuth2.Providers[i] = config
				replaced = true
			}
		}
		if !replaced {
			accounts.OAuth2.Providers = append(accounts.OAuth2.Providers, config)
		}
	}
	accounts.OAuth2.Enabled = true
	return app.Save(accounts)
}

// providerFor returns an initialized client for a configured provider.
func providerFor(app core.App, name string) (pbauth.Provider, error) {
	if !supportedProviders[name] {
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
	return config.InitProvider()
}

func providerDisplayName(name string) string {
	switch name {
	case "google":
		return "Google"
	case "oidc":
		return "your identity provider"
	}
	return name
}

// profileFrom maps a PocketBase OAuth2 user to Outline's sign-in profile,
// following plugins/google and plugins/oidc in the Node server.
func profileFrom(name string, provider pbauth.Provider, user *pbauth.AuthUser, appName string) (Profile, error) {
	raw := user.RawUser
	// PocketBase only fills Email when the provider verified it.
	email := user.Email
	verified := email != ""
	if email == "" {
		email, _ = raw["email"].(string)
	}
	email = strings.TrimSpace(email)

	p := Profile{
		Provider:      name,
		Subject:       user.Id,
		Email:         email,
		EmailVerified: verified,
		Name:          user.Name,
		AvatarURL:     user.AvatarURL,
		AccessToken:   user.AccessToken,
		RefreshToken:  user.RefreshToken,
		Expiry:        user.Expiry.Time(),
		Scopes:        provider.Scopes(),
	}
	// Outline stores languages as eg "en_US"; a bare "en" is left for the
	// app to default.
	if locale, _ := raw["locale"].(string); len(locale) == 5 {
		p.Language = strings.ReplaceAll(locale, "-", "_")
	}
	if p.Subject == "" {
		return p, errInvalidAuthentication("The provider did not return a user id")
	}

	switch name {
	case "google":
		// "hd" is the Google Workspace domain; personal accounts have none.
		hd, _ := raw["hd"].(string)
		p.ProviderID = hd
		p.Domain = hd
		p.Subdomain = slugifyDomain(hd)
		p.TeamName = capitalize(p.Subdomain)
		p.AvatarURL = strings.Replace(p.AvatarURL, "=s96-c", "=s128-c", 1)
	case "oidc":
		if email == "" {
			return p, errInvalidAuthentication("An email field was not returned in the profile, but is required.")
		}
		domain := email[strings.LastIndex(email, "@")+1:]
		if domain == "" || domain == email {
			return p, errInvalidAuthentication("The email returned by the provider is malformed.")
		}
		if p.Name == "" {
			p.Name = user.Username
		}
		if p.Name == "" {
			return p, errInvalidAuthentication(`Neither a "preferred_username" or "name" was returned in the profile, but at least one is required.`)
		}
		authURL, err := url.Parse(provider.AuthURL())
		if err != nil {
			return p, err
		}
		p.ProviderID = authURL.Hostname()
		p.Domain = domain
		p.Subdomain = slugifyDomain(domain)
		p.TeamName = appName
		if strings.HasPrefix(p.AvatarURL, "data:") {
			p.AvatarURL = ""
		}
	}
	if p.Name == "" {
		p.Name = email
	}
	return p, nil
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}
