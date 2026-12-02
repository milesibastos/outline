package auth

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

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

// scopeClaim limits what a token opens. Session tokens have none.
const scopeClaim = "scope"

// CollaborationScope is the scope of tokens that only open collaborative
// editing, like the Node server's "collaboration" JWTs. The web app reads them
// from auth.info, so unlike the httpOnly session cookie, script can see them;
// the API refuses them.
const CollaborationScope = "collaboration"

// collaborationTokenDuration matches User.getCollaborationToken.
const collaborationTokenDuration = 24 * time.Hour

const (
	userKey = "outline.user"
	teamKey = "outline.team"
)

// NewSessionToken issues a PocketBase auth token for the account, with the
// workspace added as a claim. It is signed like core.Record.NewAuthToken, so
// PocketBase accepts it as the account's token and rotating the account's
// tokenKey revokes it.
func NewSessionToken(account *core.Record, teamID string) (string, error) {
	return newToken(account, teamID, "", account.Collection().AuthToken.DurationTime())
}

// NewCollaborationToken issues a token that only opens collaborative editing
// in the workspace, for the web app to hand to the collaboration server.
func NewCollaborationToken(account *core.Record, teamID string) (string, error) {
	return newToken(account, teamID, CollaborationScope, collaborationTokenDuration)
}

func newToken(account *core.Record, teamID, scope string, duration time.Duration) (string, error) {
	collection := account.Collection()
	key := account.TokenKey() + collection.AuthToken.Secret
	claims := jwt.MapClaims{
		core.TokenClaimType:         core.TokenTypeAuth,
		core.TokenClaimId:           account.Id,
		core.TokenClaimCollectionId: collection.Id,
		core.TokenClaimRefreshable:  false,
		teamClaim:                   teamID,
	}
	if scope != "" {
		claims[scopeClaim] = scope
	}
	return security.NewJWT(claims, key, duration)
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
	s, err := UserForToken(e.App, cfg, token, requestHost(e))
	if err != nil {
		return nil, nil, nil, err
	}
	return s.User, s.Team, s.Account, nil
}

// Session is what a verified token opens.
type Session struct {
	// Account is the PocketBase auth record the token was issued to.
	Account *core.Record
	// Team is the workspace the token was issued for.
	Team *core.Record
	// User is the account's user in the workspace.
	User *core.Record
	// ExpiresAt is when the token expires.
	ExpiresAt time.Time
}

// UserForToken verifies a token the way RequireUser does and loads the
// account, workspace and workspace user. host is the hostname the request
// came to, which must belong to the token's workspace when cloud hosted.
// scopes lists the scopes accepted besides a plain session token, such as
// CollaborationScope. A missing or rejected token is an *Error.
func UserForToken(app core.App, cfg Config, token, host string, scopes ...string) (*Session, error) {
	if token == "" {
		return nil, errAuthenticationRequired()
	}

	account, err := app.FindAuthRecordByToken(token, core.TokenTypeAuth)
	if err != nil || account.Collection().Name != AccountsCollection {
		return nil, errAuthenticationRequired()
	}

	// The signature was verified above.
	claims, err := security.ParseUnverifiedJWT(token)
	if err != nil {
		return nil, errAuthenticationRequired()
	}
	if scope, _ := claims[scopeClaim].(string); scope != "" && !slices.Contains(scopes, scope) {
		return nil, errAuthenticationRequired()
	}
	teamID, _ := claims[teamClaim].(string)
	if teamID == "" {
		return nil, errAuthenticationRequired()
	}
	var expiresAt time.Time
	if exp, err := claims.GetExpirationTime(); err == nil && exp != nil {
		expiresAt = exp.Time
	}

	var team *core.Record
	if cfg.CloudHosted {
		// The workspace must also be the one the request is for.
		team, err = teamForHost(app, cfg, host)
		if err != nil {
			return nil, err
		}
		if team == nil || team.Id != teamID {
			return nil, errAuthenticationRequired()
		}
	} else {
		team, err = app.FindRecordById("teams", teamID)
		if err != nil || !team.GetDateTime("deletedAt").IsZero() {
			return nil, errAuthenticationRequired()
		}
	}
	if !team.GetDateTime("suspendedAt").IsZero() {
		return nil, errTeamSuspended()
	}

	// The literal conditions match the partial unique (accountId, teamId)
	// index, so SQLite can use it.
	user := &core.Record{}
	err = app.RecordQuery("users").
		AndWhere(dbx.NewExp("[[accountId]] != '' AND [[deletedAt]] = ''")).
		AndWhere(dbx.HashExp{"accountId": account.Id, "teamId": team.Id}).
		Limit(1).
		One(user)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errAuthenticationRequired()
	}
	if err != nil {
		return nil, err
	}
	if !user.GetDateTime("suspendedAt").IsZero() {
		return nil, errUserSuspended()
	}
	return &Session{Account: account, Team: team, User: user, ExpiresAt: expiresAt}, nil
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
