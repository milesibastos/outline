package auth

import (
	"cmp"
	"net/url"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	pbauth "ganigeorgiev.com/pocketbase/pocketbase/tools/auth"
	"golang.org/x/oauth2"
)

// Sign in with Microsoft Entra ID (Azure AD), a port of
// plugins/azure/server/auth/azure.ts. It uses PocketBase's Microsoft client
// under Outline's provider name, "azure", on the v2.0 endpoints, with the
// openid scopes added so the id_token carries the tenant ("tid") and object
// ("oid") ids Outline keys workspaces and people on.
func init() {
	pbauth.Providers["azure"] = func() pbauth.Provider {
		p := pbauth.NewMicrosoftProvider()
		p.SetScopes([]string{"openid", "profile", "email", "offline_access", "User.Read"})
		return p
	}
}

var azureSpec = providerSpec{
	// As in the plugin, a person from a tenant the workspace is not
	// connected to can still sign in to an existing user by email.
	allowEmailMatch: true,
	oauthClient:     true,
	refreshURL:      azureRefreshURL,
	authOptions:     []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("prompt", "select_account")},
	fetchExtra:      fetchAzureExtra,
	shape:           shapeAzure,
}

// azureRefreshURL is the token endpoint AzureClient.rotateToken uses: on
// premises, that of the workspace's tenant. The Node client reads the tenant
// from the access token's "tid" claim; it is also the provider id of the
// workspace's authentication provider, which is used here, as access tokens
// are not always JWTs.
func azureRefreshURL(cfg Config, provider *core.Record) string {
	tid := provider.GetString("providerId")
	if cfg.CloudHosted || tid == "" {
		return ""
	}
	return "https://login.microsoftonline.com/" + url.PathEscape(tid) + "/oauth2/v2.0/token"
}

// Keys under which fetchAzureExtra adds to the Graph profile.
const (
	azureClaims       = "outline:idToken"
	azureOrganization = "outline:organization"
)

// fetchAzureExtra adds the id_token's claims and the tenant's organization
// from Microsoft Graph to the Graph profile (/me) PocketBase fetched.
func fetchAzureExtra(provider pbauth.Provider, token *oauth2.Token, user *pbauth.AuthUser) error {
	claims := idTokenClaims(token)
	if claims == nil {
		return errGraph("Microsoft did not return an id_token")
	}
	if user.RawUser == nil {
		user.RawUser = map[string]any{}
	}
	user.RawUser[azureClaims] = map[string]any(claims)

	// The organization endpoint sits next to /me.
	me, err := url.Parse(provider.UserInfoURL())
	if err != nil {
		return err
	}
	orgURL := me.ResolveReference(&url.URL{Path: "organization"}).String()
	var org struct {
		Value []map[string]any `json:"value"`
	}
	if err := getJSON(provider, token, orgURL, &org); err != nil {
		return errGraph("Unable to load organization info from Microsoft Graph API: " + err.Error())
	}
	if len(org.Value) == 0 {
		return errGraph("Microsoft Graph API returned no organization")
	}
	user.RawUser[azureOrganization] = org.Value[0]
	return nil
}

func shapeAzure(p *Profile, _ pbauth.Provider, raw map[string]any, _ string) error {
	claims, _ := raw[azureClaims].(map[string]any)
	org, _ := raw[azureOrganization].(map[string]any)
	claim := func(key string) string { s, _ := claims[key].(string); return s }

	// userPrincipalName comes last for backwards compatibility with Outline
	// versions that did not use it.
	upn, _ := raw["userPrincipalName"].(string)
	mail, _ := raw["mail"].(string)
	email := cmp.Or(claim("email"), mail, upn)
	if email == "" {
		return errGraph("'email' property is required but could not be found in user profile.")
	}
	if claim("oid") == "" || claim("tid") == "" {
		return errGraph("Microsoft did not return the tenant and object ids")
	}

	p.Subject = claim("oid")
	p.ProviderID = claim("tid")
	p.Email = email
	p.EmailVerified = azureEmailVerified(email, claims, upn)
	if name := claim("name"); name != "" {
		p.Name = name
	}
	p.AvatarURL = claim("picture")
	p.Domain = emailDomain(email)
	p.Subdomain = slugifyDomain(p.Domain)
	p.TeamName, _ = org["displayName"].(string)
	return nil
}

// azureEmailVerified is getEmailVerified.ts: whether Microsoft verified the
// email chosen for sign-in.
func azureEmailVerified(email string, claims map[string]any, upn string) bool {
	// Unlike Graph's editable mail, the UPN is in a domain the tenant
	// verified, so it is trusted when it is the whole address.
	if strings.EqualFold(upn, email) {
		return true
	}

	// Verification claims are about the token's email, not a Graph fallback.
	if tokenEmail, _ := claims["email"].(string); !strings.EqualFold(tokenEmail, email) {
		return false
	}
	return claimTrue(claims["xms_edov"]) || claimTrue(claims["email_verified"])
}
