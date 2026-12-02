package integrations

import (
	"slices"

	"github.com/pocketbase/pocketbase/core"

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
	for k, v := range data {
		if slices.Contains(encryptedColumns, k) {
			if v == nil || v == "" {
				continue
			}

			// A value of another type is encrypted too, so none is kept in
			// plain text.
			if v, err = vault.Encrypt(secretKey, v); err != nil {
				return nil, err
			}
		}
		rec.Set(k, v)
	}
	return rec, tx.Save(rec)
}

// AuthenticationToken decrypts the token of the IntegrationAuthentication
// with the id. One that keeps no token, which SaveAuthentication leaves
// empty, has the empty token, as the @Encrypted getter's default.
func AuthenticationToken(app core.App, secretKey, id string) (string, error) {
	rec, err := app.FindRecordById(AuthenticationsCollection, id)
	if err != nil {
		return "", err
	}
	stored := rec.GetString("token")
	if stored == "" {
		return "", nil
	}
	var token string
	err = vault.Decrypt(secretKey, stored, &token)
	return token, err
}
