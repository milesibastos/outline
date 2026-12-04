// Package userauth reads and writes the provider tokens of
// user_authentications records (UserAuthentication), whose accessToken and
// refreshToken columns are encrypted under SECRET_KEY as the model's
// @Encrypted columns. Read and write them only through this package.
package userauth

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/vault"
)

// AccessToken returns the authentication's access token, decrypted.
func AccessToken(rec *core.Record, secretKey string) (string, error) {
	return vault.DecryptToken(secretKey, rec.GetString("accessToken"))
}

// RefreshToken returns the authentication's refresh token, decrypted.
func RefreshToken(rec *core.Record, secretKey string) (string, error) {
	return vault.DecryptToken(secretKey, rec.GetString("refreshToken"))
}

// SetTokens sets the authentication's tokens, encrypted. Providers often
// return a refresh token only when the person first consents, so an empty
// refresh token keeps the stored one, encrypted again under secretKey. A
// stored refresh token that no longer decrypts (SECRET_KEY changed) could
// never be used, so it is dropped rather than kept.
func SetTokens(rec *core.Record, secretKey, accessToken, refreshToken string) {
	rec.Set("accessToken", vault.EncryptToken(secretKey, accessToken))
	if refreshToken == "" {
		stored, err := RefreshToken(rec, secretKey)
		if err == nil {
			refreshToken = stored
		}
	}
	rec.Set("refreshToken", vault.EncryptToken(secretKey, refreshToken))
}
