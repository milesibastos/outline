package integrations

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/vault"
	"github.com/milesibastos/outline/pocketbase/records"
)

// AuthenticationsCollection holds IntegrationAuthentication: the tokens of
// the services integrations connect to.
const AuthenticationsCollection = "authentications"

// SaveAuthentication stores an IntegrationAuthentication with its token
// encrypted, as the model's @Encrypted token column. data holds the other
// columns (service, userId, teamId, scopes...). An empty token, of an
// app installation that keeps none, stays empty.
func SaveAuthentication(tx core.App, secretKey, token string, data map[string]any) (*core.Record, error) {
	rec, err := records.NewIn(tx, AuthenticationsCollection)
	if err != nil {
		return nil, err
	}
	rec.Load(data)
	if token != "" {
		enc, err := vault.Encrypt(secretKey, token)
		if err != nil {
			return nil, err
		}
		rec.Set("token", enc)
	}
	return rec, tx.Save(rec)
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
