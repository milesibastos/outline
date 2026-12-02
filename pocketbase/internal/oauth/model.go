package oauth

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports the models in server/models/oauth: OAuthClient,
// OAuthAuthentication and OAuthAuthorizationCode.

// Collections.
const (
	ClientsCollection         = "oauth_clients"
	AuthenticationsCollection = "oauth_authentications"
	CodesCollection           = "oauth_authorization_codes"
)

// Credential prefixes, so a leaked value is recognizable.
const (
	ClientSecretPrefix      = "ol_sk_"
	RegistrationTokenPrefix = "ol_rat_"
	RefreshTokenPrefix      = "ol_rt_"
	CodePrefix              = "ol_ac_"
)

// OAuthClientValidation in shared/validations.ts.
const (
	MaxNameLength          = 100
	MaxDescriptionLength   = 255
	MaxDeveloperNameLength = 100
	MaxDeveloperURLLength  = 1024
	MaxAvatarURLLength     = 1024
	MaxRedirectURILength   = 1024
	MaxClientIDLength      = 1024
	MaxRedirectURIs        = 20

	// MetadataDocumentPrefix starts the client_id of a client identified by
	// a client ID metadata document (CIMD): the document's URL.
	MetadataDocumentPrefix = "https://"
)

// Client is an oauth_clients record. Save c.Record, not c: PocketBase runs
// record hooks (validation, audit events) only for a *core.Record.
type Client struct{ *core.Record }

// IsMetadataDocumentClientID reports whether a client_id is the URL of a
// client ID metadata document. Generated ids never have a scheme.
func IsMetadataDocumentClientID(clientID string) bool {
	return strings.HasPrefix(clientID, MetadataDocumentPrefix)
}

// ClientID is the public client identifier.
func (c Client) ClientID() string { return c.GetString("clientId") }

// IsCIMD reports whether the client is identified by a metadata document.
// These clients belong to no workspace.
func (c Client) IsCIMD() bool { return IsMetadataDocumentClientID(c.ClientID()) }

// IsMCP reports whether the client only serves MCP: no user created it, so
// it came from dynamic registration or a metadata document.
func (c Client) IsMCP() bool { return c.GetString("createdById") == "" }

// IsDCR reports whether the client came from dynamic client registration.
func (c Client) IsDCR() bool { return c.IsMCP() && !c.IsCIMD() }

// IsConfidential reports whether the client authenticates with a secret.
func (c Client) IsConfidential() bool { return c.GetString("clientType") == ClientConfidential }

// RedirectURIs are the client's registered redirect URIs.
func (c Client) RedirectURIs() []string {
	var uris []string
	_ = c.UnmarshalJSONField("redirectUris", &uris)
	return uris
}

// Secret decrypts the client secret, which is empty for a metadata
// document client.
func (c Client) Secret(secretKey string) (string, error) {
	var secret string
	if stored := c.GetString("clientSecret"); stored != "" {
		if err := vault.Decrypt(secretKey, stored, &secret); err != nil {
			return "", err
		}
	}
	return secret, nil
}

// RotateSecret sets a new client secret, encrypted with secretKey, without
// saving the client.
func (c Client) RotateSecret(secretKey string) error {
	value, err := vault.Encrypt(secretKey, ClientSecretPrefix+security.RandomString(32))
	if err != nil {
		return err
	}
	c.Set("clientSecret", value)
	return nil
}

// RotateRegistrationToken sets a new registration access token (RFC 7592),
// storing only its hash, and returns it. It does not save the client.
func (c Client) RotateRegistrationToken() string {
	token := RegistrationTokenPrefix + security.RandomString(38)
	c.Set("registrationAccessTokenHash", security.SHA256(token))
	return token
}

// NewClient prepares a client with generated credentials, as OAuthClient's
// BeforeCreate hook: a client_id and secret, and a registration access token
// for a dynamically registered client, which is returned since only its
// hash is kept. A metadata document client gets none, as its URL is its id.
func NewClient(app core.App, secretKey string, data map[string]any) (Client, string, error) {
	r, err := records.NewIn(app, ClientsCollection)
	if err != nil {
		return Client{}, "", err
	}
	c := Client{r}
	c.Load(data)
	if c.IsCIMD() {
		return c, "", nil
	}
	c.Set("clientId", security.RandomStringWithAlphabet(20, "abcdefghijklmnopqrstuvwxyz0123456789"))
	if err := c.RotateSecret(secretKey); err != nil {
		return Client{}, "", err
	}
	token := ""
	if c.IsDCR() {
		token = c.RotateRegistrationToken()
	}
	return c, token, nil
}

// FindClient finds a live client by its record id, or returns nil.
func FindClient(app core.App, id string) (*Client, error) {
	return findClient(app, dbx.HashExp{"id": id})
}

// FindClientByClientID finds a live client by its public client_id, or
// returns nil.
func FindClientByClientID(app core.App, clientID string) (*Client, error) {
	return findClient(app, dbx.HashExp{"clientId": clientID})
}

// FindClientByRegistrationToken finds the client of a registration access
// token, or returns nil.
func FindClientByRegistrationToken(app core.App, token string) (*Client, error) {
	return findClient(app, dbx.NewExp("[[registrationAccessTokenHash]] != '' AND [[registrationAccessTokenHash]] = {:hash}",
		dbx.Params{"hash": security.SHA256(token)}))
}

// findClient returns the first live client matching where, or nil.
func findClient(app core.App, where dbx.Expression) (*Client, error) {
	r := &core.Record{}
	err := app.RecordQuery(ClientsCollection).
		AndWhere(where).
		AndWhere(dbx.HashExp{"deletedAt": ""}).
		Limit(1).
		One(r)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Client{r}, nil
}

// changedFields reports which fields of r a save validates: every field of
// a new record, and only the changed fields of an existing one, as
// Sequelize validates only the fields a save writes. Data saved before a
// validator existed, such as imported records, stays editable and deletable.
func changedFields(r *core.Record) func(field string) bool {
	if r.IsNew() {
		return func(string) bool { return true }
	}
	orig := r.Original()
	return func(field string) bool { return r.GetString(field) != orig.GetString(field) }
}

// validateClient checks a client as OAuthClient's column validators do,
// for the fields changed reports. An error is an *api.Error, worded as the
// Node API words a Sequelize validation error: "<message> (<field>)".
func validateClient(c Client, changed func(field string) bool) error {
	invalid := func(field, msg string) error { return api.ValidationError("%s (%s)", msg, field) }
	tooLong := func(field string, max int) error {
		return invalid(field, fmt.Sprintf("%s must be %d characters or less", field, max))
	}
	length := func(field string) int { return len([]rune(c.GetString(field))) }

	name := c.GetString("name")

	// MCP clients often include their endpoint in the name.
	if changed("name") && !c.IsMCP() && ContainsURL(name) {
		return invalid("name", "Must not contain a URL")
	}
	for _, f := range []struct {
		name      string
		max       int
		noURL     bool
		urlOrPath bool
	}{
		{"name", MaxNameLength, false, false},
		{"description", MaxDescriptionLength, true, false},
		{"developerName", MaxDeveloperNameLength, true, false},
		{"developerUrl", MaxDeveloperURLLength, false, true},
		{"avatarUrl", MaxAvatarURLLength, false, true},
	} {
		if !changed(f.name) {
			continue
		}
		value := c.GetString(f.name)
		if f.noURL && ContainsURL(value) {
			return invalid(f.name, "Must not contain a URL")
		}
		if f.urlOrPath && !IsURLOrRelativePath(value) {
			return invalid(f.name, "Must be a URL or relative path")
		}
		if length(f.name) > f.max {
			return tooLong(f.name, f.max)
		}
	}
	if changed("clientId") && length("clientId") > MaxClientIDLength {
		return tooLong("clientId", MaxClientIDLength)
	}
	if t := c.GetString("clientType"); changed("clientType") && t != ClientConfidential && t != ClientPublic {
		return invalid("clientType", "Validation isIn on clientType failed")
	}
	if !changed("redirectUris") {
		return nil
	}
	return validateRedirectURIs(c.RedirectURIs())
}

// validateRedirectURIs is the IsUrlList validator: 1 to MaxRedirectURIs
// unique URLs, which may use a private-use scheme.
func validateRedirectURIs(uris []string) error {
	invalid := func(msg string) error { return api.ValidationError("%s (redirectUris)", msg) }
	if len(uris) < 1 || len(uris) > MaxRedirectURIs {
		return invalid(fmt.Sprintf("Must contain between 1 and %d urls", MaxRedirectURIs))
	}
	seen := make(map[string]bool, len(uris))
	for _, u := range uris {
		if seen[u] {
			return invalid("Must not contain duplicate urls")
		}
		seen[u] = true
	}
	for _, u := range uris {
		if !IsURL(u, true) && !IsPrivateUseSchemeURL(u) {
			return invalid("Must be a valid url")
		}
	}
	return nil
}
