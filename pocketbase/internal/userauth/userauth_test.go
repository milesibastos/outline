package userauth_test

import (
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/userauth"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
)

const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func newAuthentication(refreshToken string) *core.Record {
	rec := core.NewRecord(core.NewBaseCollection("user_authentications"))
	rec.Set("refreshToken", refreshToken)
	return rec
}

func TestSetTokensKeepsTheStoredRefreshTokenEncrypted(t *testing.T) {
	// Written in plain text before tokens were encrypted.
	rec := newAuthentication("refresh-1")
	userauth.SetTokens(rec, key, "access-1", "")

	if stored := rec.GetString("refreshToken"); stored == "refresh-1" {
		t.Fatal("refresh token kept in plain text")
	}
	if got, err := userauth.RefreshToken(rec, key); got != "refresh-1" || err != nil {
		t.Fatalf("refresh token %q, %v", got, err)
	}
	if got, err := userauth.AccessToken(rec, key); got != "access-1" || err != nil {
		t.Fatalf("access token %q, %v", got, err)
	}
}

func TestSetTokensDropsARefreshTokenThatDoesNotDecrypt(t *testing.T) {
	rec := newAuthentication(vault.EncryptToken(strings.Repeat("ab", 32), "refresh-1"))
	userauth.SetTokens(rec, key, "access-1", "")

	if got, err := userauth.RefreshToken(rec, key); got != "" || err != nil {
		t.Fatalf("refresh token %q, %v", got, err)
	}
}

func TestSetTokensReplacesTheRefreshToken(t *testing.T) {
	rec := newAuthentication(vault.EncryptToken(key, "refresh-1"))
	userauth.SetTokens(rec, key, "access-2", "refresh-2")

	if got, err := userauth.RefreshToken(rec, key); got != "refresh-2" || err != nil {
		t.Fatalf("refresh token %q, %v", got, err)
	}
}

func TestSetTokensWithoutAKeyStoresPlainText(t *testing.T) {
	rec := newAuthentication("refresh-1")
	userauth.SetTokens(rec, "", "access-1", "")

	if rec.GetString("accessToken") != "access-1" || rec.GetString("refreshToken") != "refresh-1" {
		t.Fatalf("tokens %q %q", rec.GetString("accessToken"), rec.GetString("refreshToken"))
	}
}
