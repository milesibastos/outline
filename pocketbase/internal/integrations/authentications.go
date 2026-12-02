package integrations

import (
	"cmp"
	"slices"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
	"golang.org/x/sync/singleflight"

	"github.com/milesibastos/outline/pocketbase/internal/vault"
	"github.com/milesibastos/outline/pocketbase/records"
)

// AuthenticationsCollection holds IntegrationAuthentication: the tokens of
// the services integrations connect to.
const AuthenticationsCollection = "authentications"

// encryptedColumns are the columns of IntegrationAuthentication that its
// @Encrypted decorator encrypts.
var encryptedColumns = []string{"token", "refreshToken", "clientSecret"}

// SaveAuthentication stores an IntegrationAuthentication from data (service,
// userId, teamId, scopes, token...), with its token, refresh token and
// client secret encrypted, as the model's @Encrypted columns. An empty
// one, such as the token of an app installation that keeps none, stays
// empty.
func SaveAuthentication(tx core.App, secretKey string, data map[string]any) (*core.Record, error) {
	rec, err := records.NewIn(tx, AuthenticationsCollection)
	if err != nil {
		return nil, err
	}
	return rec, UpdateAuthentication(tx, secretKey, rec, data)
}

// UpdateAuthentication sets data on an IntegrationAuthentication and saves
// it, encrypting the columns SaveAuthentication does. An empty one is
// cleared.
func UpdateAuthentication(tx core.App, secretKey string, rec *core.Record, data map[string]any) error {
	for k, v := range data {
		if s, ok := v.(string); ok && s != "" && slices.Contains(encryptedColumns, k) {
			var err error
			if v, err = vault.Encrypt(secretKey, s); err != nil {
				return err
			}
		}
		rec.Set(k, v)
	}
	return tx.Save(rec)
}

// Authentication is an IntegrationAuthentication with its encrypted
// columns decrypted.
type Authentication struct {
	Record                 *core.Record
	Token, RefreshToken    string
	ClientID, ClientSecret string
}

// LoadAuthentication decrypts an IntegrationAuthentication. Empty columns
// stay empty.
func LoadAuthentication(rec *core.Record, secretKey string) (*Authentication, error) {
	a := &Authentication{Record: rec, ClientID: rec.GetString("clientId")}
	for _, c := range []struct {
		column string
		dest   *string
	}{{"token", &a.Token}, {"refreshToken", &a.RefreshToken}, {"clientSecret", &a.ClientSecret}} {
		stored := rec.GetString(c.column)
		if stored == "" {
			continue
		}
		if err := vault.Decrypt(secretKey, stored, c.dest); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// TokenResponse is what a service answers to a token refresh
// (TokenRefreshResponse).
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

// refreshes lets one refresh of a token run at a time, as the row lock of
// refreshTokenIfNeeded does in Node: SQLite would hold its only writer for
// the whole call to the service otherwise.
var refreshes singleflight.Group

// RefreshTokenIfNeeded is IntegrationAuthentication.refreshTokenIfNeeded:
// the access token, refreshed with refresh when it expires in the next five
// minutes and there is a refresh token. A failed refresh is logged and the
// current token returned, as it may still work.
func RefreshTokenIfNeeded(app core.App, secretKey string, a *Authentication, refresh func(refreshToken string) (*TokenResponse, error)) string {
	if !expiringSoon(a.Record) || a.RefreshToken == "" {
		return a.Token
	}
	service := a.Record.GetString("service")
	token, err, _ := refreshes.Do(a.Record.Id, func() (any, error) {
		// Another refresh may have finished in the meantime.
		rec, err := app.FindRecordById(AuthenticationsCollection, a.Record.Id)
		if err != nil {
			return nil, err
		}
		current, err := LoadAuthentication(rec, secretKey)
		if err != nil {
			return nil, err
		}
		if !expiringSoon(rec) || current.RefreshToken == "" {
			return current.Token, nil
		}
		app.Logger().Info("Refreshing "+service+" access token", "plugin", service)
		res, err := refresh(current.RefreshToken)
		if err != nil {
			return nil, err
		}
		expires, _ := types.ParseDateTime(time.Now().Add(time.Duration(res.ExpiresIn) * time.Second))
		err = UpdateAuthentication(app, secretKey, rec, map[string]any{
			"token":        res.AccessToken,
			"refreshToken": cmp.Or(res.RefreshToken, current.RefreshToken),
			"expiresAt":    expires,
		})
		if err != nil {
			return nil, err
		}
		app.Logger().Info("Successfully refreshed "+service+" access token", "plugin", service)
		return res.AccessToken, nil
	})
	if err != nil {
		app.Logger().Warn("Failed to refresh "+service+" access token", "error", err)
		return a.Token
	}
	return token.(string)
}

// expiringSoon is isExpiringSoon: the token expires in the next five
// minutes. One without an expiry never does.
func expiringSoon(rec *core.Record) bool {
	expires := rec.GetDateTime("expiresAt")
	return !expires.IsZero() && !expires.Time().After(time.Now().Add(5*time.Minute))
}

// AuthenticationToken decrypts the token of the IntegrationAuthentication
// with the id.
func AuthenticationToken(app core.App, secretKey, id string) (string, error) {
	rec, err := app.FindRecordById(AuthenticationsCollection, id)
	if err != nil {
		return "", err
	}
	var token string
	err = vault.Decrypt(secretKey, rec.GetString("token"), &token)
	return token, err
}
