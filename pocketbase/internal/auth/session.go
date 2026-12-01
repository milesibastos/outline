package auth

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/security"
)

// SessionCookie is the cookie the Node server keeps its session in.
const SessionCookie = "accessToken"

// teamClaim binds a session to the workspace it was issued for, so signing
// in through one workspace's provider never opens another workspace.
const teamClaim = "teamId"

const (
	userKey = "outline.user"
	teamKey = "outline.team"
)

// NewSessionToken issues a PocketBase auth token for the account, with the
// workspace added as a claim. It is signed like core.Record.NewAuthToken, so
// PocketBase accepts it as the account's token and rotating the account's
// tokenKey revokes it.
func NewSessionToken(account *core.Record, teamID string) (string, error) {
	collection := account.Collection()
	key := account.TokenKey() + collection.AuthToken.Secret
	claims := jwt.MapClaims{
		core.TokenClaimType:         core.TokenTypeAuth,
		core.TokenClaimId:           account.Id,
		core.TokenClaimCollectionId: collection.Id,
		core.TokenClaimRefreshable:  false,
		teamClaim:                   teamID,
	}
	return security.NewJWT(claims, key, collection.AuthToken.DurationTime())
}

// RequireUser is route middleware for Outline's API. It reads the session
// from the accessToken cookie or an Authorization bearer token, then loads
// the account (as e.Auth), the workspace and the workspace user, which
// CurrentUser returns. It answers 401 when any of them is missing.
func RequireUser(cfg Config) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineRequireUser",
		Func: func(e *core.RequestEvent) error {
			user, team, account, err := sessionUser(e, cfg)
			if err != nil {
				var authErr *Error
				if errors.As(err, &authErr) {
					return apiError(e, authErr)
				}
				return err
			}
			e.Auth = account
			e.Set(userKey, user)
			e.Set(teamKey, team)
			return e.Next()
		},
	}
}

// CurrentUser returns the workspace user and workspace RequireUser loaded.
func CurrentUser(e *core.RequestEvent) (user, team *core.Record) {
	user, _ = e.Get(userKey).(*core.Record)
	team, _ = e.Get(teamKey).(*core.Record)
	return user, team
}

// BearerToken returns the token of an "Authorization: Bearer" header, or "".
// A request with one is authenticated by it rather than by the cookie.
func BearerToken(e *core.RequestEvent) string {
	if header := e.Request.Header.Get("Authorization"); len(header) > 7 && strings.EqualFold(header[:7], "Bearer ") {
		return header[7:]
	}
	return ""
}

func sessionUser(e *core.RequestEvent, cfg Config) (user, team, account *core.Record, err error) {
	token := BearerToken(e)
	if token == "" {
		if c, cerr := e.Request.Cookie(SessionCookie); cerr == nil {
			token = c.Value
		}
	}
	if token == "" {
		return nil, nil, nil, errAuthenticationRequired()
	}

	account, err = e.App.FindAuthRecordByToken(token, core.TokenTypeAuth)
	if err != nil || account.Collection().Name != AccountsCollection {
		return nil, nil, nil, errAuthenticationRequired()
	}

	// The signature was verified above.
	claims, err := security.ParseUnverifiedJWT(token)
	if err != nil {
		return nil, nil, nil, errAuthenticationRequired()
	}
	teamID, _ := claims[teamClaim].(string)
	if teamID == "" {
		return nil, nil, nil, errAuthenticationRequired()
	}

	if cfg.CloudHosted {
		// The workspace must also be the one the request is for.
		team, err = teamForHost(e.App, cfg, requestHost(e))
		if err != nil {
			return nil, nil, nil, err
		}
		if team == nil || team.Id != teamID {
			return nil, nil, nil, errAuthenticationRequired()
		}
	} else {
		team, err = e.App.FindRecordById("teams", teamID)
		if err != nil || !team.GetDateTime("deletedAt").IsZero() {
			return nil, nil, nil, errAuthenticationRequired()
		}
	}
	if !team.GetDateTime("suspendedAt").IsZero() {
		return nil, nil, nil, errTeamSuspended()
	}

	// The literal conditions match the partial unique (accountId, teamId)
	// index, so SQLite can use it.
	user = &core.Record{}
	err = e.App.RecordQuery("users").
		AndWhere(dbx.NewExp("[[accountId]] != '' AND [[deletedAt]] = ''")).
		AndWhere(dbx.HashExp{"accountId": account.Id, "teamId": team.Id}).
		Limit(1).
		One(user)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, errAuthenticationRequired()
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if !user.GetDateTime("suspendedAt").IsZero() {
		return nil, nil, nil, errUserSuspended()
	}
	return user, team, account, nil
}

// apiError answers in the Node server's error shape.
func apiError(e *core.RequestEvent, err *Error) error {
	return e.JSON(err.Status, map[string]any{
		"ok":      false,
		"error":   err.ID,
		"status":  err.Status,
		"message": err.Error(),
	})
}
