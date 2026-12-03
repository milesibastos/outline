// Package auth signs people in to Outline through PocketBase.
//
// PocketBase owns identity: the "accounts" auth collection, the configured
// OAuth2 providers and their clients, linked identities (_externalAuths) and
// the signed session token. Outline keeps its workspace rules: which
// workspace a sign-in belongs to, allowed domains, invites, roles and
// disabled providers, ported from accountProvisioner.ts in Provision.
//
// The routes keep the Node server's URLs, so the web app does not change:
//
//	GET  /auth/{provider}            start a sign-in
//	GET  /auth/{provider}.callback   finish it, set the session cookie
//	POST /auth/email                 send a sign-in link (see email.go)
//	POST /api/auth.config            the providers the login page shows
//	POST /api/auth.info              the signed-in user and workspace
//	POST /api/auth.delete            sign out
package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	pbauth "github.com/pocketbase/pocketbase/tools/auth"
	"github.com/pocketbase/pocketbase/tools/security"
	"golang.org/x/oauth2"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
)

// Config holds the deployment settings sign-in depends on.
type Config struct {
	// URL is Outline's public URL (the URL environment variable). Callback
	// URLs are built from it. When empty they are built from the request.
	URL string
	// CloudHosted turns on multi-workspace mode, where the workspace comes
	// from the request's subdomain or custom domain. Otherwise the newest
	// workspace is used, as in a self-hosted Outline.
	CloudHosted bool
	// AppName names a workspace created by an OIDC sign-in. Defaults to
	// "Outline".
	AppName string
	// DefaultLanguage is a new user's language when the provider gives none.
	// Defaults to "en_US".
	DefaultLanguage string
	// SecretKey signs CSRF tokens (SECRET_KEY), which cookie requests that
	// change data through the API routes here must carry. It also encrypts
	// the provider tokens kept on user_authentications (internal/userauth).
	SecretKey string

	// Welcome, when set, creates the onboarding collection of a sign-in
	// whose Result asks for it, as the signed-in user (sessionToken). A
	// failure is logged and the sign-in goes on.
	Welcome func(e *core.RequestEvent, sessionToken string) error
}

// ConfigFromEnv reads Config from the Node server's environment variables.
func ConfigFromEnv() Config {
	return Config{
		URL:             strings.TrimRight(env.Get("URL"), "/"),
		CloudHosted:     env.Get("DEPLOYMENT") == "hosted",
		AppName:         env.Get("APP_NAME"),
		DefaultLanguage: env.Get("DEFAULT_LANGUAGE"),
		SecretKey:       env.Get("SECRET_KEY"),
	}
}

const (
	stateCookie = "oauthState"
	stateMaxAge = 10 * time.Minute
)

// Language is DEFAULT_LANGUAGE: the configured default language, or en_US.
func (cfg Config) Language() string {
	if cfg.DefaultLanguage != "" {
		return cfg.DefaultLanguage
	}
	return "en_US"
}

// Register adds the sign-in routes to the app. Provider settings found in
// the environment (GOOGLE_CLIENT_ID, OIDC_CLIENT_ID, ...) are saved on the
// accounts collection when the server starts. Sign-ins record their events
// and queue their tasks on q, when it is not nil. The email that tells an
// inviter their invite was accepted goes through the mail package either
// way.
func Register(app core.App, cfg Config, q Queue) {
	if cfg.AppName == "" {
		cfg.AppName = "Outline"
	}
	cfg.DefaultLanguage = cfg.Language()
	h := &handlers{cfg: cfg, queue: q}

	RegisterAccountCleanup(app)
	app.OnRecordCreate("user_authentications").BindFunc(touchValidated)
	app.OnRecordUpdate("user_authentications").BindFunc(touchValidated)

	// PocketBase's own OAuth2 sign-in would link identities and create
	// accounts outside Outline's rules, so it stays closed even if the
	// collection's OAuth2 switch is turned on in the dashboard.
	app.OnRecordAuthWithOAuth2Request(AccountsCollection).BindFunc(func(e *core.RecordAuthWithOAuth2RequestEvent) error {
		return e.ForbiddenError("Sign in through /auth/{provider} instead.", nil)
	})

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if err := ConfigureProviders(se.App, ProvidersFromEnv(env.Get)); err != nil {
			return err
		}
		if cfg.SecretKey == "" {
			se.App.Logger().Warn("SECRET_KEY is not set: signing out and changing API keys with a session cookie will fail the CSRF check")
		}
		if env.Get("OIDC_ISSUER_URL") != "" && env.Get("OIDC_AUTH_URI") == "" {
			se.App.Logger().Warn("OIDC_ISSUER_URL discovery is not supported yet; set OIDC_AUTH_URI, OIDC_TOKEN_URI and OIDC_USERINFO_URI to enable OIDC sign-in")
		}
		if cfg.SecretKey == "" {
			se.App.Logger().Warn("SECRET_KEY is not set: signing out with a session cookie will fail the CSRF check")
		}
		if err := vault.CheckKey(cfg.SecretKey); err != nil {
			se.App.Logger().Warn("SECRET_KEY is not 64 hex characters: sign-in providers' access and refresh tokens are stored in plain text")
		}

		se.Router.GET("/auth/{action}", h.authRoute)
		se.Router.GET("/auth/redirect", h.transferRedirect)

		// Rate limits as in the Node server, per IP address.
		byIP := func(e *core.RequestEvent) string { return e.RealIP() }
		se.Router.POST("/auth/email", h.emailStart).Bind(api.Envelope(), api.RateLimit(10, time.Hour, byIP))
		callbackLimit := api.RateLimit(5, time.Minute, byIP)
		se.Router.GET("/auth/email.callback", h.emailCallback).Bind(api.Envelope(), callbackLimit)
		se.Router.POST("/auth/email.callback", h.emailCallback).Bind(api.Envelope(), callbackLimit)
		se.Router.POST("/api/auth.config", h.config)
		se.Router.POST("/api/auth.info", h.info).Bind(api.Envelope(), RequireUser(cfg))
		// Signing out changes data, so a cookie request needs the CSRF token,
		// as the Node server's verifyCSRFToken requires.
		api.BindCSRFToken(se.Router, cfg.SecretKey)
		se.Router.POST("/api/auth.delete", h.signOut).Bind(api.Envelope(), RequireUser(cfg), RequireAppSession(),
			api.RequireCSRFToken(cfg.SecretKey, SessionCookie))
		h.registerPasskeys(se.Router, byIP)

		// RPC routes for signed-in users. Each binds the CSRF check on the
		// routes that change data.
		signedIn := se.Router.Group("/api").Bind(api.Envelope(), RequireUser(cfg))
		h.registerAPIKeys(signedIn)
		h.registerPasskeyAPI(signedIn)

		return se.Next()
	})
}

type handlers struct {
	cfg        Config
	queue      Queue
	challenges challenges
}

func (h *handlers) authRoute(e *core.RequestEvent) error {
	action := e.Request.PathValue("action")
	if name, ok := strings.CutSuffix(action, ".callback"); ok {
		return h.callback(e, name)
	}
	return h.start(e, action)
}

type oauthState struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Host     string `json:"h"`
}

// provider returns the provider's client set up for this request.
func (h *handlers) provider(e *core.RequestEvent, name string) (pbauth.Provider, error) {
	provider, err := providerFor(e.App, name)
	if err != nil {
		return nil, e.NotFoundError("", err)
	}
	provider.SetContext(e.Request.Context())
	provider.SetRedirectURL(h.baseURL(e) + "/auth/" + name + ".callback")
	return provider, nil
}

func (h *handlers) start(e *core.RequestEvent, name string) error {
	provider, err := h.provider(e, name)
	if err != nil {
		return err
	}

	st := oauthState{
		State:    security.RandomString(32),
		Verifier: security.RandomString(64),
		Host:     requestHost(e),
	}
	var opts []oauth2.AuthCodeOption
	if provider.PKCE() {
		opts = append(opts, oauth2.S256ChallengeOption(st.Verifier))
	}
	opts = append(opts, providers[name].authOptions...)

	raw, _ := json.Marshal(st)
	e.SetCookie(&http.Cookie{
		Name:     stateCookie,
		Value:    base64.RawURLEncoding.EncodeToString(raw),
		Path:     "/auth/",
		MaxAge:   int(stateMaxAge.Seconds()),
		Domain:   cookieDomain(h.cfg, requestHost(e)),
		HttpOnly: true,
		Secure:   h.secure(e),
		SameSite: http.SameSiteLaxMode,
	})
	return e.Redirect(http.StatusFound, provider.BuildAuthURL(st.State, opts...))
}

func (h *handlers) callback(e *core.RequestEvent, name string) error {
	st, err := readState(e)

	// The state cookie is single use.
	domain := cookieDomain(h.cfg, requestHost(e))
	e.SetCookie(&http.Cookie{Name: stateCookie, Path: "/auth/", Domain: domain, MaxAge: -1})
	if err != nil {
		return h.fail(e, errAuth("Missing or expired sign-in state"))
	}
	q := e.Request.URL.Query()
	if q.Get("error") != "" {
		return h.fail(e, errAuth(q.Get("error")))
	}
	if q.Get("state") == "" || q.Get("state") != st.State {
		return h.fail(e, errAuth("Sign-in state does not match"))
	}

	provider, err := h.provider(e, name)
	if err != nil {
		return err
	}

	// A provider that answers 500 or more is down, which is not the
	// person's fault: they are told it is unavailable, as passport.ts does
	// for an InternalOAuthError with a 5xx status.
	outage := &outageTransport{base: oauth2.NewClient(provider.Context(), nil).Transport}
	if outage.base == nil {
		outage.base = http.DefaultTransport
	}
	provider.SetContext(context.WithValue(provider.Context(), oauth2.HTTPClient, &http.Client{Transport: outage}))
	failProvider := func(err error) error {
		if outage.status >= http.StatusInternalServerError {
			err = errProviderUnavailable(name)
		}
		return h.fail(e, err)
	}

	var opts []oauth2.AuthCodeOption
	if provider.PKCE() {
		opts = append(opts, oauth2.VerifierOption(st.Verifier))
	}
	token, err := provider.FetchToken(q.Get("code"), opts...)
	if err != nil {
		e.App.Logger().Warn("Failed to fetch the OAuth2 token", "provider", name, "error", err)
		return failProvider(errAuth("Failed to fetch the OAuth2 token"))
	}
	authUser, err := provider.FetchAuthUser(token)
	if err != nil {
		e.App.Logger().Warn("Failed to fetch the OAuth2 user", "provider", name, "error", err)
		return failProvider(errAuth("Failed to fetch the OAuth2 user"))
	}
	if fetchExtra := providers[name].fetchExtra; fetchExtra != nil {
		if err := fetchExtra(provider, token, authUser); err != nil {
			// fail logs unexpected errors; a refusal's reason, such as a
			// Graph error, is logged here, and so is an outage's cause,
			// which fail no longer sees once failProvider replaces it.
			var authErr *Error
			switch {
			case outage.status >= http.StatusInternalServerError:
				e.App.Logger().Warn("Failed to fetch the provider's details", "provider", name, "status", outage.status, "error", err)
			case errors.As(err, &authErr):
				e.App.Logger().Info("Sign-in refused by the provider's details", "provider", name, "error", err)
			}
			return failProvider(err)
		}
	}
	profile, err := profileFrom(name, provider, authUser, h.cfg.AppName)
	if err != nil {
		return h.fail(e, err)
	}

	team, err := teamForHost(e.App, h.cfg, st.Host)
	if err != nil {
		return err
	}
	teamID := ""
	if team != nil {
		teamID = team.Id
	}

	result, err := Provision(e.App, h.cfg, h.queue, teamID, profile, e.RealIP())
	if err != nil {
		return h.fail(e, err)
	}
	if result.Welcome && h.cfg.Welcome != nil {
		if err := h.welcome(e, result); err != nil {
			e.App.Logger().Error("Failed to create the onboarding collection", "teamId", result.Team.Id, "error", err)
		}
	}

	return h.startSession(e, result.Account, result.User, result.Team, name)
}

// welcome runs cfg.Welcome as the signed-in user. When cloud hosted the
// sign-in finishes on the URL setting's host, where the workspace's session
// is refused (UserForToken), so the hook gets the request on the workspace's
// own host.
func (h *handlers) welcome(e *core.RequestEvent, result *Result) error {
	token, err := NewSessionToken(result.Account, result.Team.Id, "")
	if err != nil {
		return err
	}
	if !h.cfg.CloudHosted {
		return h.cfg.Welcome(e, token)
	}
	u, err := url.Parse(TeamURL(h.cfg, result.Team))
	if err != nil || u.Host == "" {
		return h.cfg.Welcome(e, token)
	}
	onTeam := &core.RequestEvent{App: e.App}
	onTeam.Request = e.Request.Clone(e.Request.Context())
	onTeam.Request.Host = u.Host
	onTeam.Response = e.Response
	return h.cfg.Welcome(onTeam, token)
}

// startSession sets the session cookie for the account in the workspace and
// sends the browser to the landing page of user, the account's user in the
// workspace. service names the sign-in method.
func (h *handlers) startSession(e *core.RequestEvent, account, user, team *core.Record, service string) error {
	sessionToken, err := NewSessionToken(account, team.Id, service)
	if err != nil {
		return err
	}
	domain := cookieDomain(h.cfg, requestHost(e))
	expires := time.Now().Add(account.Collection().AuthToken.DurationTime())
	e.SetCookie(&http.Cookie{
		Name:     SessionCookie,
		Value:    sessionToken,
		Path:     "/",
		Domain:   domain,
		Expires:  expires,
		HttpOnly: true,
		Secure:   h.secure(e),
		SameSite: http.SameSiteLaxMode,
	})
	api.ClearCSRFCookie(e)

	// A hint for the login page, as in the Node server.
	e.SetCookie(&http.Cookie{
		Name:     "lastSignedIn",
		Value:    service,
		Path:     "/",
		Domain:   domain,
		Expires:  time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		SameSite: http.SameSiteStrictMode,
	})

	// When cloud hosted, sign-in finishes on the URL setting's host, so
	// send the browser on to the workspace. The cookie only reaches a custom
	// domain when the sign-in finished on it, so otherwise the browser goes
	// to the workspace's subdomain, or stays on this host.
	target := teamURL(h.cfg, team)
	if domain := team.GetString("domain"); domain != "" && !strings.EqualFold(domain, requestHost(e)) {
		target = subdomainURL(h.cfg, team)
	}
	landing, err := landingPath(e.App, user, team)
	if err != nil {
		// The session cookie is already set, so a failed lookup still sends
		// the signed-in user into the workspace instead of an error page.
		e.App.Logger().Error("Failed to find the sign-in landing page", "userId", user.Id, "error", err)
		landing = "/home"
	}
	return e.Redirect(http.StatusFound, target+landing)
}

func (h *handlers) fail(e *core.RequestEvent, err error) error {
	var authErr *Error
	if !errors.As(err, &authErr) {
		e.App.Logger().Error("Sign-in failed", "error", err)
		authErr = errAuth("")
	}
	location := "/?notice=" + url.QueryEscape(authErr.Notice())
	switch {
	case authErr.ID == "auth_error" && authErr.Message != "":
		location += "&description=" + url.QueryEscape(authErr.Message)
	case authErr.ID == "provider_unavailable":
		location += "&provider=" + url.QueryEscape(authErr.Message)
	}
	return e.Redirect(http.StatusFound, location)
}

// outageTransport keeps the status of the provider's last answer, so a
// failed step can tell an outage from a refusal. It serves one sign-in and
// sends the requests through base, the transport the context had before.
type outageTransport struct {
	base   http.RoundTripper
	status int
}

func (t *outageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(req)
	if err == nil {
		t.status = res.StatusCode
	}
	return res, err
}

func readState(e *core.RequestEvent) (*oauthState, error) {
	c, err := e.Request.Cookie(stateCookie)
	if err != nil {
		return nil, err
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return nil, err
	}
	st := &oauthState{}
	if err := json.Unmarshal(raw, st); err != nil {
		return nil, err
	}
	if st.State == "" || st.Verifier == "" {
		return nil, errors.New("invalid state")
	}
	return st, nil
}

type providerConfig struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	AuthURL string `json:"authUrl"`
}

// config is auth.config: the workspace name and its sign-in options.
func (h *handlers) config(e *core.RequestEvent) error {
	team, err := teamForHost(e.App, h.cfg, requestHost(e))
	if err != nil {
		return err
	}
	configured, err := SignInProviders(e.App)
	if err != nil {
		return err
	}

	// enabled[name] is false when the workspace has the provider but none of
	// its records are enabled; such a provider is hidden.
	enabled := map[string]bool{}
	data := map[string]any{"hostname": e.Request.Host}
	if team != nil {
		data["name"] = team.GetString("name")
		records, err := e.App.FindAllRecords("authentication_providers", dbx.HashExp{"teamId": team.Id})
		if err != nil {
			return err
		}
		for _, r := range records {
			enabled[r.GetString("name")] = enabled[r.GetString("name")] || r.GetBool("enabled")
		}
	}

	list := []providerConfig{}
	for _, p := range configured {
		if on, known := enabled[p.Name]; known && !on {
			continue
		}
		list = append(list, providerConfig{ID: p.Name, Name: p.DisplayName, AuthURL: "/auth/" + p.Name})
	}
	if EmailSigninEnabled(e.App, team) {
		list = append(list, providerConfig{ID: "email", Name: "Email", AuthURL: "/auth/email"})
	}
	if team != nil && team.GetBool("passkeysEnabled") {
		has, err := teamHasPasskeys(e.App, team.Id)
		if err != nil {
			return err
		}
		if has {
			list = append(list, providerConfig{ID: "passkeys", Name: "Passkeys", AuthURL: "/auth/passkeys"})
		}
	}
	data["providers"] = list
	return e.JSON(http.StatusOK, map[string]any{"data": data})
}

// signOut is auth.delete. Rotating the account's token key revokes every
// session of the account, as the Node server rotates the user's jwtSecret.
func (h *handlers) signOut(e *core.RequestEvent) error {
	e.Auth.RefreshTokenKey()
	if err := e.App.Save(e.Auth); err != nil {
		return err
	}
	if token, _, err := requestToken(e); err == nil && token != "" {
		forgetRateLimitToken(token)
	}
	e.SetCookie(&http.Cookie{Name: SessionCookie, Value: "", Path: "/", Domain: cookieDomain(h.cfg, requestHost(e)), MaxAge: -1})
	api.ClearCSRFCookie(e)
	return e.JSON(http.StatusOK, map[string]any{"success": true})
}

func (h *handlers) baseURL(e *core.RequestEvent) string { return BaseURL(h.cfg, e) }

func (h *handlers) secure(e *core.RequestEvent) bool {
	return strings.HasPrefix(h.baseURL(e), "https://")
}

func requestHost(e *core.RequestEvent) string {
	return strings.ToLower((&url.URL{Host: e.Request.Host}).Hostname())
}
