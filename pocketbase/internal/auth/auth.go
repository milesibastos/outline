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
//	POST /api/auth.config            the providers the login page shows
//	POST /api/auth.info              the signed-in user and workspace
//	POST /api/auth.delete            sign out
package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"golang.org/x/oauth2"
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
	// AppName names a workspace created by an OIDC sign-in.
	AppName string
}

// ConfigFromEnv reads Config from the Node server's environment variables.
func ConfigFromEnv() Config {
	appName := os.Getenv("APP_NAME")
	if appName == "" {
		appName = "Outline"
	}
	return Config{
		URL:         strings.TrimRight(os.Getenv("URL"), "/"),
		CloudHosted: os.Getenv("DEPLOYMENT") == "hosted",
		AppName:     appName,
	}
}

const (
	stateCookie = "oauthState"
	stateMaxAge = 10 * time.Minute
)

// Register adds the sign-in routes to the app. Provider settings found in
// the environment (GOOGLE_CLIENT_ID, OIDC_CLIENT_ID, ...) are saved on the
// accounts collection when the server starts.
func Register(app core.App, cfg Config) {
	if cfg.AppName == "" {
		cfg.AppName = "Outline"
	}
	h := &handlers{cfg: cfg}

	// PocketBase's own OAuth2 endpoint would create or link accounts without
	// Outline's rules, and commits the link before authRule is checked.
	app.OnRecordAuthWithOAuth2Request(AccountsCollection).BindFunc(func(e *core.RecordAuthWithOAuth2RequestEvent) error {
		return e.ForbiddenError("Sign in through /auth/"+e.ProviderName+" instead.", nil)
	})

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if err := ConfigureProviders(se.App, ProvidersFromEnv(os.Getenv)); err != nil {
			return err
		}

		se.Router.GET("/auth/{action}", h.authRoute)
		se.Router.POST("/api/auth.config", h.config)
		se.Router.POST("/api/auth.info", h.info).Bind(RequireUser(cfg))
		se.Router.POST("/api/auth.delete", h.signOut).Bind(RequireUser(cfg))

		return se.Next()
	})
}

type handlers struct {
	cfg Config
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

func (h *handlers) start(e *core.RequestEvent, name string) error {
	provider, err := providerFor(e.App, name)
	if err != nil {
		return e.NotFoundError("", err)
	}
	provider.SetContext(e.Request.Context())
	provider.SetRedirectURL(h.baseURL(e) + "/auth/" + name + ".callback")

	st := oauthState{
		State:    security.RandomString(32),
		Verifier: security.RandomString(64),
		Host:     requestHost(e),
	}
	var opts []oauth2.AuthCodeOption
	if provider.PKCE() {
		opts = append(opts, oauth2.S256ChallengeOption(st.Verifier))
	}
	if name == "google" {
		opts = append(opts,
			oauth2.AccessTypeOffline,
			oauth2.SetAuthURLParam("prompt", "select_account consent"))
	}

	raw, _ := json.Marshal(st)
	e.SetCookie(&http.Cookie{
		Name:     stateCookie,
		Value:    base64.RawURLEncoding.EncodeToString(raw),
		Path:     "/auth/",
		MaxAge:   int(stateMaxAge.Seconds()),
		HttpOnly: true,
		Secure:   h.secure(e),
		SameSite: http.SameSiteLaxMode,
	})
	return e.Redirect(http.StatusFound, provider.BuildAuthURL(st.State, opts...))
}

func (h *handlers) callback(e *core.RequestEvent, name string) error {
	st, err := readState(e)
	// The state cookie is single use.
	e.SetCookie(&http.Cookie{Name: stateCookie, Path: "/auth/", MaxAge: -1})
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

	provider, err := providerFor(e.App, name)
	if err != nil {
		return e.NotFoundError("", err)
	}
	provider.SetContext(e.Request.Context())
	provider.SetRedirectURL(h.baseURL(e) + "/auth/" + name + ".callback")

	var opts []oauth2.AuthCodeOption
	if provider.PKCE() {
		opts = append(opts, oauth2.VerifierOption(st.Verifier))
	}
	token, err := provider.FetchToken(q.Get("code"), opts...)
	if err != nil {
		return h.fail(e, errAuth("Failed to fetch the OAuth2 token"))
	}
	authUser, err := provider.FetchAuthUser(token)
	if err != nil {
		return h.fail(e, errAuth("Failed to fetch the OAuth2 user"))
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

	result, err := Provision(e.App, teamID, profile, e.RealIP())
	if err != nil {
		return h.fail(e, err)
	}
	if !result.Team.GetDateTime("suspendedAt").IsZero() {
		return h.fail(e, errTeamSuspended())
	}
	if !result.User.GetDateTime("suspendedAt").IsZero() {
		return h.fail(e, errUserSuspended())
	}

	result.User.Set("lastSignedInAt", time.Now())
	result.User.Set("lastSignedInIp", e.RealIP())
	if err := e.App.Save(result.User); err != nil {
		return err
	}

	sessionToken, err := NewSessionToken(result.Account, result.Team.Id)
	if err != nil {
		return err
	}
	expires := time.Now().Add(result.Account.Collection().AuthToken.DurationTime())
	e.SetCookie(&http.Cookie{
		Name:     SessionCookie,
		Value:    sessionToken,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   h.secure(e),
		SameSite: http.SameSiteLaxMode,
	})
	// A hint for the login page, as in the Node server.
	e.SetCookie(&http.Cookie{
		Name:     "lastSignedIn",
		Value:    name,
		Path:     "/",
		Expires:  time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		SameSite: http.SameSiteStrictMode,
	})
	return e.Redirect(http.StatusFound, "/home")
}

func (h *handlers) fail(e *core.RequestEvent, err error) error {
	var authErr *Error
	if !errors.As(err, &authErr) {
		e.App.Logger().Error("Sign-in failed", "error", err)
		authErr = errAuth("")
	}
	return e.Redirect(http.StatusFound, "/?notice="+url.QueryEscape(authErr.Notice()))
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
	accounts, err := e.App.FindCachedCollectionByNameOrId(AccountsCollection)
	if err != nil {
		return err
	}

	disabled := map[string]bool{}
	data := map[string]any{"hostname": e.Request.Host}
	if team != nil {
		data["name"] = team.GetString("name")
		providers, err := e.App.FindAllRecords("authentication_providers")
		if err != nil {
			return err
		}
		enabled := map[string]bool{}
		for _, p := range providers {
			if p.GetString("teamId") != team.Id {
				continue
			}
			if p.GetBool("enabled") {
				enabled[p.GetString("name")] = true
			} else if !enabled[p.GetString("name")] {
				disabled[p.GetString("name")] = true
			}
		}
		for name := range enabled {
			delete(disabled, name)
		}
	}

	list := []providerConfig{}
	for _, p := range accounts.OAuth2.Providers {
		if !supportedProviders[p.Name] || disabled[p.Name] {
			continue
		}
		display := p.DisplayName
		if display == "" {
			if provider, err := p.InitProvider(); err == nil {
				display = provider.DisplayName()
			}
		}
		list = append(list, providerConfig{ID: p.Name, Name: display, AuthURL: "/auth/" + p.Name})
	}
	data["providers"] = list
	return e.JSON(http.StatusOK, map[string]any{"data": data})
}

// info is a minimal auth.info: enough for the web app to know who is
// signed in. The full presenters belong to the API port.
func (h *handlers) info(e *core.RequestEvent) error {
	user, team := CurrentUser(e)
	return e.JSON(http.StatusOK, map[string]any{
		"data": map[string]any{
			"user": map[string]any{
				"id":        user.Id,
				"name":      user.GetString("name"),
				"email":     user.GetString("email"),
				"avatarUrl": user.GetString("avatarUrl"),
				"role":      user.GetString("role"),
				"language":  user.GetString("language"),
			},
			"team": map[string]any{
				"id":        team.Id,
				"name":      team.GetString("name"),
				"subdomain": team.GetString("subdomain"),
				"avatarUrl": team.GetString("avatarUrl"),
			},
		},
	})
}

// signOut is auth.delete. Rotating the account's token key revokes every
// session of the account, as the Node server rotates the user's jwtSecret.
func (h *handlers) signOut(e *core.RequestEvent) error {
	e.Auth.RefreshTokenKey()
	if err := e.App.Save(e.Auth); err != nil {
		return err
	}
	e.SetCookie(&http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1})
	return e.JSON(http.StatusOK, map[string]any{"success": true})
}

func (h *handlers) baseURL(e *core.RequestEvent) string {
	if h.cfg.URL != "" {
		return h.cfg.URL
	}
	scheme := "http"
	if e.IsTLS() || strings.EqualFold(e.Request.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + e.Request.Host
}

func (h *handlers) secure(e *core.RequestEvent) bool {
	return strings.HasPrefix(h.baseURL(e), "https://")
}

func requestHost(e *core.RequestEvent) string {
	host := e.Request.Host
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
		host = host[:i]
	}
	return strings.ToLower(host)
}
