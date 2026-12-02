package oauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// This file ports the authorize, token and revoke endpoints of
// server/routes/oauth/index.ts, with the authorization code and refresh
// token grants of @node-oauth/oauth2-server as Outline configures it:
// public clients may refresh without a secret, a refresh always rotates the
// refresh token, and PKCE only allows S256.

// The library's parameter formats (@node-oauth/formats, RFC 6749 Appendix A)
// and the PKCE verifier ABNF (RFC 7636 §4.1).
var (
	vschar       = regexp.MustCompile(`^[\x20-\x7E]+$`)
	nchar        = regexp.MustCompile(`^[\-._\w]+$`)
	nqschar      = regexp.MustCompile(`^[\x20-\x21\x23-\x5B\x5D-\x7E]+$`)
	uriFormat    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]+:`)
	codeVerifier = regexp.MustCompile(`^[A-Za-z0-9.\-_~]{43,128}$`)
	basicAuth    = regexp.MustCompile(`(?i)^\s*basic\b`)
)

// bindRoutes adds the /oauth routes, the discovery documents and /sse.
func (h *handlers) bindRoutes(r *router.Router[*core.RequestEvent]) {
	byIP := func(e *core.RequestEvent) string { return e.RealIP() }
	perHour := func(n int) *hook.Handler[*core.RequestEvent] { return api.RateLimit(n, time.Hour, byIP) }

	g := r.Group("/oauth").Bind(envelope(), api.RequireCSRFToken(h.deps.SecretKey, auth.SessionCookie))
	g.POST("/authorize", h.authorize).Bind(perHour(100))
	g.POST("/token", h.token).Bind(perHour(100))
	g.POST("/revoke", h.revoke).Bind(perHour(100))
	g.POST("/register", h.register).Bind(perHour(5))
	g.GET("/register/{clientId}", h.readRegistration)
	g.PUT("/register/{clientId}", h.updateRegistration).Bind(perHour(10))
	g.DELETE("/register/{clientId}", h.deleteRegistration).Bind(perHour(10))

	r.GET("/.well-known/oauth-authorization-server", h.authorizationServerMetadata)
	r.GET("/.well-known/oauth-protected-resource", h.protectedResourceMetadata)
	r.GET("/.well-known/oauth-protected-resource/mcp", h.protectedResourceMetadata)
	// MCP clients probe for the legacy HTTP+SSE transport, which the
	// application shell must not answer.
	r.GET("/sse", func(e *core.RequestEvent) error { return e.NoContent(http.StatusNotFound) })
}

// readParams reads a urlencoded form or a JSON object as koa-body does,
// keeping the string values, which are all the OAuth parameters.
func readParams(e *core.RequestEvent) (url.Values, error) {
	if isForm(e) {
		// The CSRF check may already have parsed the form.
		if err := e.Request.ParseForm(); err != nil {
			return nil, api.InvalidRequestError("invalid form body")
		}
		return e.Request.PostForm, nil
	}
	b, err := api.ReadBody(e)
	if err != nil {
		return nil, err
	}
	values := url.Values{}
	for k, raw := range b {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			values.Set(k, s)
		}
	}
	return values, nil
}

func isForm(e *core.RequestEvent) bool {
	t, _, _ := mime.ParseMediaType(e.Request.Header.Get("Content-Type"))
	return t == "application/x-www-form-urlencoded"
}

// param is a parameter from the body, or else the query string, as the
// library's authorize handler reads them.
func param(e *core.RequestEvent, body url.Values, key string) string {
	if v := body.Get(key); v != "" {
		return v
	}
	return e.Request.URL.Query().Get(key)
}

// parseScope is parseScope in the library: nil when no scope is sent.
func parseScope(scope string, sent bool) ([]string, error) {
	if !sent {
		return nil, nil
	}
	scope = strings.TrimSpace(scope)
	if !nqschar.MatchString(scope) {
		return nil, errInvalidScope("Invalid parameter: `scope`")
	}
	return strings.Fields(scope), nil
}

// validateScope is OAuthInterface.validateScope: OAuth clients may request
// any valid scope except the root wildcard.
func validateScope(scope []string) ([]string, error) {
	for _, s := range scope {
		if !auth.IsValidScope(s, false) {
			return nil, errInvalidScope("Invalid scope: Requested scope is invalid")
		}
	}
	if scope == nil {
		scope = []string{}
	}
	return scope, nil
}

// authorize issues an authorization code to the signed-in user and
// redirects to the client.
func (h *handlers) authorize(e *core.RequestEvent) error {
	// Consent is given interactively, so only a session may authorize a
	// client. An API key or access token must never mint credentials for
	// another client.
	if err := auth.Authenticate(e, h.deps.Auth); err != nil {
		return err
	}
	if auth.CurrentAuthType(e) != auth.AuthTypeApp {
		return &api.Error{Status: http.StatusForbidden, ID: "authorization_error", Message: "Invalid authentication type"}
	}
	user, team := auth.CurrentUser(e)

	body, err := readParams(e)
	if err != nil {
		return err
	}
	clientID := body.Get("client_id")
	if clientID == "" {
		return api.ValidationError("Missing client_id")
	}
	// A metadata document client is fetched again when its cached copy has
	// expired, so that the redirect URI check uses fresh data.
	client, err := FindOrFetchClient(e.App, clientID, policy.NewActor(user, team))
	if err != nil {
		return err
	}
	if client == nil || !policy.CanOAuthClient(policy.NewActor(user, team), "read", client.Record) {
		return api.AuthorizationError()
	}
	// Metadata document clients are public and cannot prove a loopback
	// redirect URI, so PKCE with S256 is required.
	if client.IsCIMD() && (body.Get("code_challenge") == "" || strings.TrimSpace(body.Get("code_challenge_method")) != "S256") {
		return api.ValidationError("PKCE with code_challenge_method S256 is required")
	}

	if err := checkAuthorizeClient(e, body, client); err != nil {
		return err
	}
	redirectURI := param(e, body, "redirect_uri")
	if redirectURI == "" {
		redirectURI = client.RedirectURIs()[0]
	}
	state := param(e, body, "state")
	if state == "" {
		return errInvalidRequest("Missing parameter: `state`")
	}
	if !vschar.MatchString(state) {
		return errInvalidRequest("Invalid parameter: `state`")
	}
	if param(e, body, "allowed") == "false" {
		return errAccessDenied("Access denied: user denied access to application")
	}
	_, scopeInBody := body["scope"]
	scopeSent := scopeInBody || e.Request.URL.Query().Has("scope")
	requested, err := parseScope(param(e, body, "scope"), scopeSent)
	if err != nil {
		return err
	}
	scope, err := validateScope(requested)
	if err != nil {
		return err
	}
	switch responseType := param(e, body, "response_type"); {
	case responseType == "":
		return errInvalidRequest("Missing parameter: `response_type`")
	case responseType != "code":
		return errUnsupportedResponseType("Unsupported response type: `response_type` is not supported")
	}
	challenge := param(e, body, "code_challenge")
	method := param(e, body, "code_challenge_method")
	switch {
	case method == "plain":
		return errInvalidRequest(`Invalid request: ` + "`code_challenge_method`" + ` "plain" is not allowed; use "S256"`)
	case method != "" && method != "S256":
		return errInvalidRequest("Invalid request: transform algorithm '" + method + "' not supported")
	case method == "":
		method = "S256"
	}
	if challenge == "" {
		method = ""
	}

	code, err := saveCode(e.App, h.cfg, *client, user, redirectURI, scope, challenge, method)
	if err != nil {
		return err
	}
	location, err := url.Parse(redirectURI)
	if err != nil {
		return errInvalidRequest("Invalid request: `redirect_uri` is not a valid URI")
	}
	q := location.Query()
	q.Set("code", code)
	q.Set("state", state)
	location.RawQuery = q.Encode()
	return e.Redirect(http.StatusFound, location.String())
}

// checkAuthorizeClient is the library's getClient for the authorize
// endpoint: the client must have redirect URIs and the requested one must be
// registered and valid.
func checkAuthorizeClient(e *core.RequestEvent, body url.Values, client *Client) error {
	clientID := param(e, body, "client_id")
	if !vschar.MatchString(clientID) {
		return errInvalidRequest("Invalid parameter: `client_id`")
	}
	redirectURI := param(e, body, "redirect_uri")
	if redirectURI != "" && !uriFormat.MatchString(redirectURI) {
		return errInvalidRequest("Invalid request: `redirect_uri` is not a valid URI")
	}
	if len(client.RedirectURIs()) == 0 {
		return errInvalidClient("Invalid client: missing client `redirectUri`")
	}
	if redirectURI != "" && !validRedirectURI(*client, redirectURI) {
		return errInvalidClient("Invalid client: `redirect_uri` does not match client value")
	}
	return nil
}

// validRedirectURI is OAuthInterface.validateRedirectUri: the URI must be
// registered for the client and valid.
func validRedirectURI(c Client, uri string) bool {
	return IsRegisteredRedirectURI(c.RedirectURIs(), uri) && IsValidRedirectURI(uri)
}

// tokenResponse is the body the token route answers with.
func tokenResponse(t Token) map[string]any {
	return map[string]any{
		"access_token":  t.AccessToken,
		"refresh_token": t.RefreshToken,
		// RFC 6749 gives expires_in in seconds.
		"expires_in": int(time.Until(t.AccessTokenExpiresAt).Round(time.Second).Seconds()),
		"token_type": "Bearer",
		"scope":      strings.Join(t.Scope, " "),
	}
}

// token exchanges an authorization code or a refresh token for tokens.
func (h *handlers) token(e *core.RequestEvent) error {
	body, err := readParams(e)
	if err != nil {
		return err
	}
	if _, ok := body["grant_type"]; !ok {
		return api.ValidationError("grant_type: Required")
	}
	grantType := body.Get("grant_type")
	clientID := body.Get("client_id")
	clientSecret := body.Get("client_secret")
	refreshToken := body.Get("refresh_token")

	// Only client_secret_post is advertised, so reject HTTP Basic
	// credentials, which the checks below would not see.
	if basicAuth.MatchString(e.Request.Header.Get("Authorization")) {
		return errInvalidClient("Unsupported client authentication method, send credentials in the request body")
	}

	// The library does not require a secret for the refresh_token grant or
	// for PKCE requests, so it is required here for confidential clients.
	if clientSecret == "" {
		if grantType == "refresh_token" && refreshToken == "" {
			return api.ValidationError("Missing refresh_token for refresh_token grant type")
		}
		if clientID == "" {
			return api.ValidationError("Missing client_id")
		}
		client, err := FindClientByClientID(e.App, clientID)
		if err != nil {
			return err
		}
		if client == nil {
			return errInvalidClient("Invalid client_id")
		}
		if client.IsConfidential() {
			return errInvalidClient("Missing client_secret for confidential client")
		}
	}

	if !isForm(e) {
		return errInvalidRequest("Invalid request: content must be application/x-www-form-urlencoded")
	}
	client, err := h.tokenClient(e, grantType, body)
	if err != nil {
		return err
	}

	if grantType == "" {
		return errInvalidRequest("Missing parameter: `grant_type`")
	}
	if !nchar.MatchString(grantType) && !uriFormat.MatchString(grantType) {
		return errInvalidRequest("Invalid parameter: `grant_type`")
	}
	var t Token
	switch grantType {
	case "authorization_code":
		t, err = h.codeGrant(e, body, *client)
	case "refresh_token":
		t, err = h.refreshGrant(e, body, *client)
	case "client_credentials", "password":
		return errUnauthorizedClient("Unauthorized client: `grant_type` is invalid")
	default:
		return errUnsupportedGrantType("Unsupported grant type: `grant_type` is invalid")
	}
	if err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	e.Response.Header().Set("Pragma", "no-cache")
	return e.JSON(http.StatusOK, tokenResponse(t))
}

// tokenClient is the library's getClient for the token endpoint: the
// client of the credentials in the body, which must match its secret when
// one is sent.
func (h *handlers) tokenClient(e *core.RequestEvent, grantType string, body url.Values) (*Client, error) {
	clientID := body.Get("client_id")
	secret := body.Get("client_secret")
	pkce := grantType == "authorization_code" && body.Get("code_verifier") != ""
	// Client authentication is required except to refresh.
	authRequired := grantType != "refresh_token"
	if clientID == "" || (secret == "" && authRequired && !pkce) {
		return nil, errInvalidClient("Invalid client: cannot retrieve client credentials")
	}
	if !vschar.MatchString(clientID) {
		return nil, errInvalidRequest("Invalid parameter: `client_id`")
	}
	if secret != "" && !vschar.MatchString(secret) {
		return nil, errInvalidRequest("Invalid parameter: `client_secret`")
	}
	client, err := FindClientByClientID(e.App, clientID)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errInvalidClient("Invalid client: client is invalid")
	}
	if secret != "" {
		stored, err := client.Secret(h.deps.SecretKey)
		if err != nil {
			return nil, err
		}
		if subtle.ConstantTimeCompare([]byte(stored), []byte(secret)) != 1 {
			return nil, errInvalidClient("Invalid client: client is invalid")
		}
	}
	return client, nil
}

// codeGrant is the authorization_code grant: the code is consumed before
// it is checked further, so it is exchanged at most once.
func (h *handlers) codeGrant(e *core.RequestEvent, body url.Values, client Client) (Token, error) {
	raw := body.Get("code")
	if raw == "" {
		return Token{}, errInvalidRequest("Missing parameter: `code`")
	}
	if !vschar.MatchString(raw) {
		return Token{}, errInvalidRequest("Invalid parameter: `code`")
	}
	code, user, err := findCode(e.App, raw)
	if err != nil {
		return Token{}, err
	}
	if code == nil || code.GetString("oauthClientId") != client.Id {
		return Token{}, errInvalidGrant("Invalid grant: authorization code is invalid")
	}
	if code.GetDateTime("expiresAt").Time().Before(time.Now()) {
		return Token{}, errInvalidGrant("Invalid grant: authorization code has expired")
	}
	redirectURI := code.GetString("redirectUri")
	if redirectURI != "" && !uriFormat.MatchString(redirectURI) {
		return Token{}, errInvalidGrant("Invalid grant: `redirect_uri` is not a valid URI")
	}
	consumed, err := consumeCode(e.App, raw)
	if err != nil {
		return Token{}, err
	}
	if !consumed {
		return Token{}, errInvalidGrant("Invalid grant: authorization code is invalid")
	}
	if err := verifyPKCE(body.Get("code_verifier"), code); err != nil {
		return Token{}, err
	}
	if redirectURI != "" {
		requested := param(e, body, "redirect_uri")
		if !uriFormat.MatchString(requested) {
			return Token{}, errInvalidRequest("Invalid request: `redirect_uri` is not a valid URI")
		}
		if requested != redirectURI {
			return Token{}, errInvalidRequest("Invalid request: `redirect_uri` is invalid")
		}
	}
	var scope []string
	_ = code.UnmarshalJSONField("scope", &scope)
	if scope, err = validateScope(scope); err != nil {
		return Token{}, err
	}
	return saveToken(e.App, h.cfg, client, grantUser{user, code.GetString("grantId")}, scope)
}

// verifyPKCE checks the code verifier against the code's challenge.
func verifyPKCE(verifier string, code *core.Record) error {
	challenge := code.GetString("codeChallenge")
	if challenge == "" {
		if verifier != "" {
			return errInvalidGrant("Invalid grant: code verifier is invalid")
		}
		return nil
	}
	method := code.GetString("codeChallengeMethod")
	if method == "plain" {
		return errInvalidRequest(`Invalid request: ` + "`code_challenge_method`" + ` "plain" is not allowed; use "S256"`)
	}
	if verifier == "" {
		return errInvalidGrant("Missing parameter: `code_verifier`")
	}
	if !codeVerifier.MatchString(verifier) {
		return errInvalidRequest("Invalid parameter: `code_verifier`")
	}
	sum := sha256.Sum256([]byte(verifier))
	hash := base64.RawURLEncoding.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(hash), []byte(challenge)) != 1 {
		return errInvalidGrant("Invalid grant: code verifier is invalid")
	}
	return nil
}

// refreshGrant is the refresh_token grant: the refresh token is revoked
// and a new pair issued for the same grant, with the same or fewer scopes.
func (h *handlers) refreshGrant(e *core.RequestEvent, body url.Values, client Client) (Token, error) {
	raw := body.Get("refresh_token")
	if raw == "" {
		return Token{}, errInvalidRequest("Missing parameter: `refresh_token`")
	}
	if !vschar.MatchString(raw) {
		return Token{}, errInvalidRequest("Invalid parameter: `refresh_token`")
	}
	a, user, owner, err := refreshTokenGrant(e.App, raw)
	if err != nil {
		return Token{}, err
	}
	if a == nil {
		return Token{}, errInvalidGrant("Invalid grant: refresh token is invalid")
	}
	if owner.ClientID() != client.ClientID() {
		return Token{}, errInvalidGrant("Invalid grant: refresh token was issued to another client")
	}
	if exp := a.GetDateTime("refreshTokenExpiresAt"); !exp.IsZero() && exp.Time().Before(time.Now()) {
		return Token{}, errInvalidGrant("Invalid grant: refresh token has expired")
	}

	var original []string
	_ = a.UnmarshalJSONField("scope", &original)
	_, sent := body["scope"]
	requested, err := parseScope(body.Get("scope"), sent)
	if err != nil {
		return Token{}, err
	}
	scope := original
	if requested != nil {
		// A stored scope is always an array, which the library treats as
		// present even when it is empty.
		for _, s := range requested {
			if !slices.Contains(original, s) {
				return Token{}, errInvalidScope("Invalid scope: Unable to add extra scopes")
			}
		}
		scope = requested
	}

	revoked, err := revokeRefreshToken(e.App, raw)
	if err != nil {
		return Token{}, err
	}
	if !revoked {
		return Token{}, errInvalidGrant("Invalid grant: refresh token is invalid or could not be revoked")
	}
	return saveToken(e.App, h.cfg, client, grantUser{user, a.GetString("grantId")}, scope)
}

// revoke revokes an access or refresh token (RFC 7009). Unknown tokens are
// not an error, as the client could not act on one.
func (h *handlers) revoke(e *core.RequestEvent) error {
	body, err := readParams(e)
	if err != nil {
		return err
	}
	if _, ok := body["token"]; !ok {
		return api.ValidationError("token: Required")
	}
	token := body.Get("token")

	field := ""
	switch {
	case strings.HasPrefix(token, auth.OAuthAccessTokenPrefix):
		field = "accessTokenHash"
	case strings.HasPrefix(token, RefreshTokenPrefix):
		field = "refreshTokenHash"
	}
	if field != "" {
		a, _, _, err := findAuthentication(e.App, field, token)
		if err != nil {
			return err
		}
		if a != nil {
			a.Set("deletedAt", types.NowDateTime())
			ctx := reqctx.WithEvent(anonymousContext(e), reqctx.EventOptions{Name: "delete"})
			if err := e.App.SaveWithContext(ctx, a); err != nil {
				return err
			}
		}
	}
	return e.JSON(http.StatusOK, map[string]any{"success": true})
}
