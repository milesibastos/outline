package auth

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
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
	live := func(collection, id string) (*core.Record, error) {
		r, err := LiveRecord(e.App, collection, id)
		if err == nil && r == nil {
			err = invalid
		}
		return r, err
	}
	client, err := live("oauth_clients", authn.GetString("oauthClientId"))
	if err != nil {
		return nil, err
	}
	user, err := live("users", authn.GetString("userId"))
	if err != nil {
		return nil, err
	}
	team, err := live("teams", user.GetString("teamId"))
	if err != nil {
		return nil, err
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

// LiveRecord returns the record unless it is missing or deleted, in which
// case it returns nil.
func LiveRecord(app core.App, collection, id string) (*core.Record, error) {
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

// touchOAuth records that an access token and its client were used.
func touchOAuth(e *core.RequestEvent, authn, client *core.Record) {
	touchLastActive(e, authn)
	touchLastActive(e, client)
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

// IsCustomDomain is parseDomain(host).custom: whether host is neither the
// base domain of the URL setting nor one of its subdomains. host must be
// lowercased, without a port or a trailing dot.
func IsCustomDomain(cfg Config, host string) bool {
	base := baseDomain(cfg)
	return host != base && !strings.HasSuffix(host, "."+base)
}

// TeamURL is Team.url: the workspace's subdomain URL when cloud hosted,
// otherwise the URL setting, or else the request's origin.
func TeamURL(e *core.RequestEvent, cfg Config, team *core.Record) string {
	return (&handlers{cfg: cfg}).teamBaseURL(e, team)
}

// RequestHost is the hostname a request came to, lowercased and without
// its port.
func RequestHost(e *core.RequestEvent) string { return requestHost(e) }
