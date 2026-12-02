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

// Outline's authentication types (AuthenticationType in shared/types).
const (
	// AuthTypeApp is a session from signing in.
	AuthTypeApp = "app"
	// AuthTypeAPI is an API key.
	AuthTypeAPI = "api"
)

const authTypeKey = "outline.authType"

// RequireUser is route middleware for Outline's API. It reads the session
// from the accessToken cookie or an Authorization bearer token, which may
// also be an API key, then loads the account (as e.Auth, left nil for an
// API key whose user has none), the workspace and the workspace user, which
// CurrentUser returns. It answers 401 when any of them is missing, and 403
// when an API key's scope does not cover the route.
func RequireUser(cfg Config) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineRequireUser",
		Func: func(e *core.RequestEvent) error {
			s, err := sessionUser(e, cfg)
			if err == nil {
				err = s.authorize(e)
			}
			if err != nil {
				var authErr *Error
				if errors.As(err, &authErr) {
					return apiError(e, authErr)
				}
				return err
			}
			s.set(e)
			return e.Next()
		},
	}
}

// RequireAppSession is route middleware, bound after RequireUser, for
// routes that change how someone signs in, which an API key must not reach.
func RequireAppSession() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineRequireAppSession",
		Func: func(e *core.RequestEvent) error {
			if CurrentAuthType(e) != AuthTypeApp {
				return apiError(e, errAuthorization("Invalid authentication type"))
			}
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

// CurrentAuthType returns how the request RequireUser loaded was
// authenticated: AuthTypeApp or AuthTypeAPI.
func CurrentAuthType(e *core.RequestEvent) string {
	t, _ := e.Get(authTypeKey).(string)
	return t
}

// session is who a request is authenticated as.
type session struct {
	user, team, account *core.Record
	authType            string
	// scope is an API key's scope, nil when it may reach every route.
	scope []string
	// apiKey is the key of an API key session, nil otherwise.
	apiKey *core.Record
}

// authorize refuses a route outside an API key's scope.
func (s *session) authorize(e *core.RequestEvent) error {
	if s.scope != nil && !canAccess(e.Request.URL.Path, s.scope) {
		return errAuthorization("API key does not have access to this resource")
	}
	return nil
}

// set makes the session the request's, once authorize has let it through,
// and marks an API key used.
func (s *session) set(e *core.RequestEvent) {
	if s.account != nil {
		e.Auth = s.account
	}
	e.Set(userKey, s.user)
	e.Set(teamKey, s.team)
	e.Set(authTypeKey, s.authType)
	if s.apiKey != nil {
		touchAPIKey(e, s.apiKey)
	}
}

func sessionUser(e *core.RequestEvent, cfg Config) (*session, error) {
	token, fromCookie := "", false
	if header := e.Request.Header.Get("Authorization"); header != "" {
		// As parseAuthentication: the header has two parts, and only the
		// Bearer scheme gives a token.
		parts := strings.Split(header, " ")
		if len(parts) != 2 {
			return nil, errAuthentication(`Bad Authorization header format. Format is "Authorization: Bearer <token>"`)
		}
		if strings.EqualFold(parts[0], "Bearer") {
			token = parts[1]
		}
	} else if c, err := e.Request.Cookie(SessionCookie); err == nil {
		token, fromCookie = c.Value, true
	}
	if token == "" {
		return nil, errAuthenticationRequired()
	}

	var s *session
	var err error
	if isAPIKey(token) {
		if fromCookie {
			return nil, errAuthentication("API key must not be passed in the cookie")
		}
		s, err = apiKeySession(e, token)
	} else {
		s, err = appSession(e, cfg, token)
	}
	if err != nil {
		return nil, err
	}
	if !s.team.GetDateTime("suspendedAt").IsZero() {
		return nil, errTeamSuspended()
	}
	if !s.user.GetDateTime("suspendedAt").IsZero() {
		return nil, errUserSuspended()
	}
	return s, nil
}

// appSession loads the session of a PocketBase account token.
func appSession(e *core.RequestEvent, cfg Config, token string) (*session, error) {
	account, err := e.App.FindAuthRecordByToken(token, core.TokenTypeAuth)
	if err != nil || account.Collection().Name != AccountsCollection {
		return nil, errAuthenticationRequired()
	}

	// The signature was verified above.
	claims, err := security.ParseUnverifiedJWT(token)
	if err != nil {
		return nil, errAuthenticationRequired()
	}
	teamID, _ := claims[teamClaim].(string)
	if teamID == "" {
		return nil, errAuthenticationRequired()
	}

	var team *core.Record
	if cfg.CloudHosted {
		// The workspace must also be the one the request is for.
		team, err = teamForHost(e.App, cfg, requestHost(e))
		if err != nil {
			return nil, err
		}
		if team == nil || team.Id != teamID {
			return nil, errAuthenticationRequired()
		}
	} else {
		team, err = e.App.FindRecordById("teams", teamID)
		if err != nil || !team.GetDateTime("deletedAt").IsZero() {
			return nil, errAuthenticationRequired()
		}
	}

	// The literal conditions match the partial unique (accountId, teamId)
	// index, so SQLite can use it.
	user := &core.Record{}
	err = e.App.RecordQuery("users").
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
	return &session{user: user, team: team, account: account, authType: AuthTypeApp}, nil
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
