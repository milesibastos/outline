package auth

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/golang-jwt/jwt/v5"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// SessionCookie is the cookie the Node server keeps its session in.
const SessionCookie = "accessToken"

// teamClaim binds a session to the workspace it was issued for, so signing
// in through one workspace's provider never opens another workspace.
const teamClaim = "teamId"

// scopeClaim limits what a token opens. Session tokens have none.
const scopeClaim = "scope"

// serviceClaim names the sign-in method a session came from, eg "google"
// or "email", as the Node server's session JWTs do.
const serviceClaim = "service"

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
// workspace added as a claim, and the sign-in method (service) when given.
// It is signed like core.Record.NewAuthToken, so PocketBase accepts it as
// the account's token and rotating the account's tokenKey revokes it.
func NewSessionToken(account *core.Record, teamID, service string) (string, error) {
	return newToken(account, teamID, "", service, account.Collection().AuthToken.DurationTime())
}

// NewCollaborationToken issues a token that only opens collaborative editing
// in the workspace, for the web app to hand to the collaboration server.
func NewCollaborationToken(account *core.Record, teamID string) (string, error) {
	return newToken(account, teamID, CollaborationScope, "", collaborationTokenDuration)
}

func newToken(account *core.Record, teamID, scope, service string, duration time.Duration) (string, error) {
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
	if service != "" {
		claims[serviceClaim] = service
	}
	return security.NewJWT(claims, key, duration)
}

// Outline's authentication types (AuthenticationType in shared/types).
const (
	// AuthTypeApp is a session from signing in.
	AuthTypeApp = "app"
	// AuthTypeAPI is an API key.
	AuthTypeAPI = "api"
	// AuthTypeMCP is a request an MCP tool makes for its client.
	AuthTypeMCP = "mcp"
)

type mcpKey struct{}

// AsMCP marks the requests made with ctx as an MCP tool's: they are
// authenticated by their credential as usual, but recorded with
// AuthTypeMCP, as Outline records the changes its MCP tools make. Their
// route is not checked against the credential's scope: a tool is only
// listed for the scopes that reach it (AuthenticationHelper.canAccess),
// and the Node tools call commands, which no route scope limits, so a
// tool may call a route its scope does not name (documents.search for
// list_documents, documents.archive for delete_document).
func AsMCP(ctx context.Context) context.Context { return context.WithValue(ctx, mcpKey{}, true) }

// isMCP tells whether the request is an MCP tool's (AsMCP).
func isMCP(e *core.RequestEvent) bool { return e.Request.Context().Value(mcpKey{}) != nil }

const (
	authTypeKey = "outline.authType"
	serviceKey  = "outline.service"
)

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
			if err := Authenticate(e, cfg); err != nil {
				var authErr *Error
				if errors.As(err, &authErr) {
					return apiError(e, authErr)
				}
				return err
			}
			return e.Next()
		},
	}
}

// Authenticate is RequireUser for a route that answers errors in its own
// format: it loads the session the same way, and returns the error (an
// *Error) instead of answering it.
func Authenticate(e *core.RequestEvent, cfg Config) error {
	s, err := sessionUser(e, cfg)
	if err == nil {
		err = s.authorize(e)
	}
	if err != nil {
		return err
	}
	s.set(e)
	return nil
}

// RequireAppSession is route middleware, bound after RequireUser, for
// routes that change how someone signs in, which an API key must not reach.
func RequireAppSession() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineRequireAppSession",
		Func: func(e *core.RequestEvent) error {
			if err := CheckAppSession(e); err != nil {
				return apiError(e, err)
			}
			return e.Next()
		},
	}
}

// CheckAppSession is RequireAppSession for a route that answers errors in
// its own format: it refuses a request not made with a session.
func CheckAppSession(e *core.RequestEvent) *Error { return CheckAuthType(e, AuthTypeApp) }

// CheckAuthType is auth({ type }): it refuses a request authenticated other
// than as one of the allowed types.
func CheckAuthType(e *core.RequestEvent, allowed ...string) *Error {
	if !slices.Contains(allowed, CurrentAuthType(e)) {
		return errAuthorization("Invalid authentication type")
	}
	return nil
}

// CurrentUser returns the workspace user and workspace RequireUser loaded.
func CurrentUser(e *core.RequestEvent) (user, team *core.Record) {
	user, _ = e.Get(userKey).(*core.Record)
	team, _ = e.Get(teamKey).(*core.Record)
	return user, team
}

// CurrentAuthType returns how the request RequireUser loaded was
// authenticated: AuthTypeApp, AuthTypeAPI or AuthTypeOAuth, or AuthTypeMCP
// for an MCP tool's request (AsMCP).
func CurrentAuthType(e *core.RequestEvent) string {
	t, _ := e.Get(authTypeKey).(string)
	return t
}

// currentService is the sign-in method of the request's session, "" when
// its token names none (an API key or OAuth token, or an older session).
func currentService(e *core.RequestEvent) string {
	s, _ := e.Get(serviceKey).(string)
	return s
}

// session is who a request is authenticated as.
type session struct {
	user, team, account *core.Record
	authType            string
	// service is the sign-in method of a session token, if it names one.
	service string
	// scope is an API key's scope, nil when it may reach every route.
	scope []string
	// apiKey is the key of an API key session, nil otherwise.
	apiKey *core.Record

	// oauth is the oauth_authentications record of an OAuth access token,
	// and oauthClient its client, nil otherwise.
	oauth, oauthClient *core.Record
}

// authorize refuses a route outside an API key's scope. An MCP tool's
// request is not refused: its tool was listed for the scope (see AsMCP).
func (s *session) authorize(e *core.RequestEvent) error {
	if isMCP(e) {
		return nil
	}
	if s.oauth != nil {
		if !oauthCanAccess(e.Request.URL.Path, s.scope) {
			return errAuthorization("Access token does not have access to this resource")
		}
		return nil
	}
	if s.scope != nil && !scopeCanAccess(e.Request.URL.Path, s.scope) {
		return errAuthorization("API key does not have access to this resource")
	}
	return nil
}

// scopeCanAccess is the canAccess of scoped API keys and OAuth tokens: the
// MCP endpoint needs any well-formed scope (its tools check their own), and
// API routes a scope that covers them.
func scopeCanAccess(path string, scope []string) bool {
	if strings.HasPrefix(path, "/mcp") {
		return slices.ContainsFunc(scope, func(s string) bool { return IsValidScope(s, true) })
	}
	return api.CanAccess(path, scope)
}

// set makes the session the request's, once authorize has let it through,
// and marks the user, workspace and API key or OAuth token used.
func (s *session) set(e *core.RequestEvent) {
	if s.account != nil {
		e.Auth = s.account
	}
	e.Set(userKey, s.user)
	e.Set(teamKey, s.team)
	authType := s.authType
	if isMCP(e) {
		authType = AuthTypeMCP
	}
	e.Set(authTypeKey, authType)
	e.Set(serviceKey, s.service)
	e.Set(scopeKey, s.scope)
	touchActive(e, s.user, s.team)
	if s.apiKey != nil {
		touchAPIKey(e, s.apiKey)
	}
	if s.oauth != nil {
		touchOAuth(e, s.oauth, s.oauthClient)
	}
}

// requestToken is parseAuthentication: the token of the Authorization
// header, or else of the session cookie.
func requestToken(e *core.RequestEvent) (token string, fromCookie bool, err error) {
	if header := e.Request.Header.Get("Authorization"); header != "" {
		// The header has two parts, and only the Bearer scheme gives a token.
		parts := strings.Split(header, " ")
		if len(parts) != 2 {
			return "", false, errAuthentication(`Bad Authorization header format. Format is "Authorization: Bearer <token>"`)
		}
		if strings.EqualFold(parts[0], "Bearer") {
			return parts[1], false, nil
		}
		return "", false, nil
	}
	if c, err := e.Request.Cookie(SessionCookie); err == nil {
		return c.Value, true, nil
	}
	return "", false, nil
}

func sessionUser(e *core.RequestEvent, cfg Config) (*session, error) {
	token, fromCookie, err := requestToken(e)
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, errAuthenticationRequired()
	}

	var s *session
	if strings.HasPrefix(token, OAuthAccessTokenPrefix) {
		s, err = oauthSession(e, token, fromCookie)
	} else if isAPIKey(token) {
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
	s, err := UserForToken(e.App, cfg, token, requestHost(e))
	if err != nil {
		return nil, err
	}
	return &session{user: s.User, team: s.Team, account: s.Account, authType: AuthTypeApp, service: s.Service}, nil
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
	// Service is the sign-in method the session came from, if the token
	// names one.
	Service string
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
	service, _ := claims[serviceClaim].(string)
	return &Session{Account: account, Team: team, User: user, ExpiresAt: expiresAt, Service: service}, nil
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
