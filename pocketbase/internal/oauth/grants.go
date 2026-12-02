package oauth

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports the token storage of server/utils/oauth/OAuthInterface.ts
// and the finders of OAuthAuthentication and OAuthAuthorizationCode.

// refreshTokenReuseInterval is how long a rotated refresh token may be
// replayed without revoking its grant, so that a client's concurrent
// refresh requests do not lose the grant to a benign race.
const refreshTokenReuseInterval = 10 * time.Second

// newToken is a prefix and 32 random bytes in hex, like the library's
// generateAccessToken, generateRefreshToken and generateAuthorizationCode.
func newToken(prefix string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// Token is an issued access token with its refresh token.
type Token struct {
	AccessToken          string
	AccessTokenExpiresAt time.Time
	RefreshToken         string
	Scope                []string
}

// grantUser is who a code or refresh token was issued to, and the grant
// it belongs to.
type grantUser struct {
	user    *core.Record
	grantID string
}

// saveToken stores a new authentication for the grant, with fresh access
// and refresh tokens (OAuthInterface.saveToken).
func saveToken(app core.App, cfg Config, client Client, g grantUser, scope []string) (Token, error) {
	now := time.Now()
	t := Token{
		AccessToken:          newToken(auth.OAuthAccessTokenPrefix),
		AccessTokenExpiresAt: now.Add(cfg.AccessTokenLifetime),
		RefreshToken:         newToken(RefreshTokenPrefix),
		Scope:                scope,
	}
	r, err := records.NewIn(app, AuthenticationsCollection)
	if err != nil {
		return Token{}, err
	}
	grantID := g.grantID
	if grantID == "" {
		grantID = uuid.NewString()
	}
	r.Load(map[string]any{
		"accessTokenHash":       security.SHA256(t.AccessToken),
		"refreshTokenHash":      security.SHA256(t.RefreshToken),
		"accessTokenExpiresAt":  t.AccessTokenExpiresAt,
		"refreshTokenExpiresAt": now.Add(cfg.RefreshTokenLifetime),
		"scope":                 scope,
		"oauthClientId":         client.Id,
		"userId":                g.user.Id,
		"grantId":               grantID,
	})
	return t, app.Save(r)
}

// findLive returns the first record of collection matching where whose
// deletedAt is empty, or nil.
func findLive(app core.App, collection string, where dbx.Expression) (*core.Record, error) {
	r := &core.Record{}
	err := app.RecordQuery(collection).AndWhere(where).AndWhere(dbx.HashExp{"deletedAt": ""}).Limit(1).One(r)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// liveUser returns the user unless it is missing or deleted.
func liveUser(app core.App, id string) (*core.Record, error) {
	return findLive(app, "users", dbx.HashExp{"id": id})
}

// findAuthentication finds the live authentication whose access or refresh
// token hashes to the token, with its live user and client, as
// OAuthAuthentication.findByAccessToken and findByRefreshToken.
func findAuthentication(app core.App, field, token string) (*core.Record, *core.Record, *Client, error) {
	a, err := findLive(app, AuthenticationsCollection, dbx.HashExp{field: security.SHA256(token)})
	if err != nil || a == nil {
		return nil, nil, nil, err
	}
	user, err := liveUser(app, a.GetString("userId"))
	if err != nil || user == nil {
		return nil, nil, nil, err
	}
	client, err := FindClient(app, a.GetString("oauthClientId"))
	if err != nil || client == nil {
		return nil, nil, nil, err
	}
	return a, user, client, nil
}

// revokeGrant deletes every authentication and authorization code of a
// grant, after a refresh token was reused (RFC 9700).
func revokeGrant(app core.App, grantID string) error {
	return app.RunInTransaction(func(tx core.App) error {
		if err := revokeGrants(tx, dbx.HashExp{"grantId": grantID}); err != nil {
			return err
		}
		_, err := tx.NonconcurrentDB().Delete(CodesCollection, dbx.HashExp{"grantId": grantID}).Execute()
		return err
	})
}

// refreshTokenGrant finds the authentication of a refresh token for the
// refresh_token grant (OAuthInterface.getRefreshToken). A token that was
// already rotated or revoked is reuse: its whole grant is revoked, unless
// it was rotated within refreshTokenReuseInterval. It returns nil for a
// token that cannot be used.
func refreshTokenGrant(app core.App, token string) (*core.Record, *core.Record, *Client, error) {
	a, user, client, err := findAuthentication(app, "refreshTokenHash", token)
	if err != nil || a != nil {
		return a, user, client, err
	}

	old := &core.Record{}
	err = app.RecordQuery(AuthenticationsCollection).
		AndWhere(dbx.HashExp{"refreshTokenHash": security.SHA256(token)}).Limit(1).One(old)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	deleted := old.GetDateTime("deletedAt")
	replay := !deleted.IsZero() && time.Since(deleted.Time()) < refreshTokenReuseInterval
	if grantID := old.GetString("grantId"); grantID != "" && !replay {
		return nil, nil, nil, revokeGrant(app, grantID)
	}
	return nil, nil, nil, nil
}

// revokeRefreshToken deletes the live authentication of a refresh token.
// The update is atomic, so of concurrent requests rotating one refresh token
// only one succeeds (OAuthAuthentication.revokeByRefreshToken).
func revokeRefreshToken(app core.App, token string) (bool, error) {
	res, err := app.NonconcurrentDB().Update(AuthenticationsCollection,
		dbx.Params{"deletedAt": types.NowDateTime().String()},
		dbx.HashExp{"refreshTokenHash": security.SHA256(token), "deletedAt": ""}).Execute()
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// findCode finds an authorization code with its live user
// (OAuthAuthorizationCode.findByCode).
func findCode(app core.App, code string) (*core.Record, *core.Record, error) {
	c := &core.Record{}
	err := app.RecordQuery(CodesCollection).
		AndWhere(dbx.HashExp{"authorizationCodeHash": security.SHA256(code)}).Limit(1).One(c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	user, err := liveUser(app, c.GetString("userId"))
	if err != nil || user == nil {
		return nil, nil, err
	}
	return c, user, nil
}

// consumeCode deletes an authorization code so it is exchanged once. The
// delete is atomic, so of concurrent exchanges only one succeeds
// (OAuthAuthorizationCode.consume).
func consumeCode(app core.App, code string) (bool, error) {
	res, err := app.NonconcurrentDB().Delete(CodesCollection,
		dbx.HashExp{"authorizationCodeHash": security.SHA256(code)}).Execute()
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// saveCode stores an authorization code for a new grant
// (OAuthInterface.saveAuthorizationCode) and returns the code.
func saveCode(app core.App, cfg Config, client Client, user *core.Record, redirectURI string, scope []string, challenge, method string) (string, error) {
	code := newToken(CodePrefix)
	r, err := records.NewIn(app, CodesCollection)
	if err != nil {
		return "", err
	}
	r.Load(map[string]any{
		"authorizationCodeHash": security.SHA256(code),
		"expiresAt":             time.Now().Add(cfg.CodeLifetime),
		"scope":                 scope,
		"redirectUri":           redirectURI,
		"codeChallenge":         challenge,
		"codeChallengeMethod":   strings.TrimSpace(method),
		"oauthClientId":         client.Id,
		"userId":                user.Id,
		"grantId":               uuid.NewString(),
	})
	return code, app.Save(r)
}
