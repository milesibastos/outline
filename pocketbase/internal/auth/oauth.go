package auth

import (
	"cmp"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"
)

// Access tokens of Outline's OAuth provider (internal/oauth), the OAuth
// branch of server/middlewares/authentication.ts and
// OAuthAuthentication.canAccess.
//
// An access token is "ol_at_" and 64 hex characters. Only its SHA-256 hash
// is stored, in oauth_authentications. RequireUser accepts it as a bearer
// token, never in the cookie, and refuses routes outside its scope.

// AuthTypeOAuth is an access token of an OAuth client.
const AuthTypeOAuth = "oauth"

// OAuthAccessTokenPrefix starts every OAuth access token.
const OAuthAccessTokenPrefix = "ol_at_"

const scopeKey = "outline.scope"

// oauthActivityInterval is how stale lastActiveAt may be before a request
// writes it again, as in OAuthAuthentication.updateActiveAt.
const oauthActivityInterval = 5 * time.Minute

// oauthSession loads the user of an OAuth access token, checking it has not
// expired.
func oauthSession(e *core.RequestEvent, token string, fromCookie bool) (*session, error) {
	if fromCookie {
		return nil, errAuthentication("OAuth access token must be passed in the Authorization header")
	}
	invalid := errAuthentication("Invalid access token")

	authn := &core.Record{}
	err := e.App.RecordQuery("oauth_authentications").
		AndWhere(dbx.HashExp{"accessTokenHash": security.SHA256(token), "deletedAt": ""}).
		Limit(1).
		One(authn)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalid
	}
	if err != nil {
		return nil, err
	}
	client, err := liveRecord(e.App, "oauth_clients", authn.GetString("oauthClientId"))
	if err != nil || client == nil {
		return nil, cmp.Or(err, error(invalid))
	}
	user, err := liveRecord(e.App, "users", authn.GetString("userId"))
	if err != nil || user == nil {
		return nil, cmp.Or(err, error(invalid))
	}
	team, err := liveRecord(e.App, "teams", user.GetString("teamId"))
	if err != nil || team == nil {
		return nil, cmp.Or(err, error(invalid))
	}
	if authn.GetDateTime("accessTokenExpiresAt").Time().Before(time.Now()) {
		return nil, errAuthentication("Access token is expired")
	}

	var scope []string
	_ = authn.UnmarshalJSONField("scope", &scope)
	if scope == nil {
		scope = []string{}
	}
	var account *core.Record
	if id := user.GetString("accountId"); id != "" {
		account, _ = e.App.FindRecordById(AccountsCollection, id)
	}
	return &session{
		user: user, team: team, account: account, authType: AuthTypeOAuth,
		scope: scope, oauth: authn, oauthClient: client,
	}, nil
}

// liveRecord returns the record unless it is missing or deleted, in which
// case it returns nil.
func liveRecord(app core.App, collection, id string) (*core.Record, error) {
	r, err := app.FindRecordById(collection, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !r.GetDateTime("deletedAt").IsZero() {
		return nil, nil
	}
	return r, nil
}

// oauthCanAccess is OAuthAuthentication.canAccess: revoking is always
// allowed, the MCP endpoint needs any well-formed scope (tools check their
// own), and API routes need a scope that covers them.
func oauthCanAccess(path string, scope []string) bool {
	if path == "/oauth/revoke" {
		return true
	}
	if strings.HasPrefix(path, "/mcp") {
		return slices.ContainsFunc(scope, func(s string) bool { return IsValidScope(s, true) })
	}
	return canAccess(path, scope)
}

// touchOAuth records that an access token and its client were used, at most
// every five minutes. Raw updates leave updatedAt alone, as Node's silent
// saves do.
func touchOAuth(e *core.RequestEvent, authn, client *core.Record) {
	now := types.NowDateTime().String()
	for _, r := range []*core.Record{authn, client} {
		if last := r.GetDateTime("lastActiveAt"); !last.IsZero() && time.Since(last.Time()) <= oauthActivityInterval {
			continue
		}
		_, err := e.App.NonconcurrentDB().Update(r.Collection().Name,
			dbx.Params{"lastActiveAt": now}, dbx.HashExp{"id": r.Id}).Execute()
		if err != nil {
			e.App.Logger().Warn("Could not update lastActiveAt", "collection", r.Collection().Name, "id", r.Id, "error", err)
		}
	}
}

// IsValidScope is AuthenticationHelper.isValidScope: whether scope is a
// well-formed API scope. Without allowRootWildcard, the scopes that reach
// everything ("*" and "/api/*.*") are refused, as OAuth clients may not
// request them.
func IsValidScope(scope string, allowRootWildcard bool) bool {
	if !scopeGrammar.MatchString(scope) {
		return false
	}
	return allowRootWildcard || (scope != "*" && scope != "/api/*.*")
}

// CanAccess is AuthenticationHelper.canAccess: whether one of the scopes
// covers the route path.
func CanAccess(path string, scopes []string) bool { return canAccess(path, scopes) }

// CurrentScope is the scope of the request's API key or OAuth access token,
// nil when the credential may reach every route.
func CurrentScope(e *core.RequestEvent) []string {
	s, _ := e.Get(scopeKey).([]string)
	return s
}

// TeamForHost is getTeamFromContext: the workspace a request to host is
// for, or nil when there is none.
func TeamForHost(app core.App, cfg Config, host string) (*core.Record, error) {
	return teamForHost(app, cfg, host)
}

// TeamURL is Team.url: the workspace's subdomain URL when cloud hosted,
// otherwise the URL setting, or else the request's origin.
func TeamURL(e *core.RequestEvent, cfg Config, team *core.Record) string {
	return (&handlers{cfg: cfg}).teamBaseURL(e, team)
}

// RequestHost is the hostname a request came to, lowercased and without
// its port.
func RequestHost(e *core.RequestEvent) string { return requestHost(e) }
