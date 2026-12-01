package auth

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	pbauth "github.com/pocketbase/pocketbase/tools/auth"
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

	providers["azure"] = providerSpec{
		authOptions: []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("prompt", "select_account")},
		fetchExtra:  fetchAzureExtra,
		shape:       shapeAzure,
	}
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
	user.RawUser[azureClaims] = map[string]any(claims)

	// The organization endpoint sits next to /me, which tests point
	// elsewhere.
	orgURL := strings.TrimSuffix(provider.UserInfoURL(), "/me") + "/organization"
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
	email := firstNonEmpty(claim("email"), mail, upn)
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
	for _, key := range []string{"xms_edov", "email_verified"} {
		if v := claims[key]; v == true || v == "true" {
			return true
		}
	}
	return false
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
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode >= 400 {
		return fmt.Errorf("GET %s (%d): %s", url, res.StatusCode, body)
	}
	return json.Unmarshal(body, v)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
