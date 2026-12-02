package oauth

import (
	"context"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// This file ports dynamic client registration (RFC 7591) and its
// management endpoint (RFC 7592) from server/routes/oauth/index.ts, with
// registrationAuth and presentDCRClient.

// UploadLogoTask is the background task that copies a client's logo to
// file storage, so the consent screen never loads it from a host the client
// controls.
const UploadLogoTask = "UploadOAuthClientLogoTask"

// untitledClient names a registration without a client_name, which RFC 7591
// makes optional.
const untitledClient = "Untitled application"

// registration is a RegisterSchema or RegisterUpdateSchema body.
type registration struct {
	name         string
	redirectURIs []string
	authMethod   string
	clientURI    string
	logoURI      string
}

// readRegistration validates a registration body as the zod schemas do,
// reporting the first invalid field in the schema's order. An update must
// name the client and cannot change how it authenticates.
func readRegistration(b api.Body, update bool) (registration, error) {
	var r registration
	invalid := func(field, format string, args ...any) error {
		return api.ValidationError("%s: %s", field, fmt.Sprintf(format, args...))
	}

	name, ok, err := api.Get[string](b, "client_name")
	switch {
	case err != nil:
		return r, err
	case !ok && update:
		return r, invalid("client_name", "Required")
	case ok && name == "":
		return r, invalid("client_name", "Too small: expected string to have >=1 characters")
	case utf8.RuneCountInString(name) > MaxNameLength:
		return r, invalid("client_name", "Too big: expected string to have <=%d characters", MaxNameLength)
	}
	r.name = name

	uris, ok, err := api.Get[[]string](b, "redirect_uris")
	switch {
	case err != nil:
		return r, err
	case !ok:
		return r, invalid("redirect_uris", "Required")
	case len(uris) < 1:
		return r, invalid("redirect_uris", "Too small: expected array to have >=1 items")
	case len(uris) > MaxRedirectURIs:
		return r, invalid("redirect_uris", "expected array to have <=%d items, received %d", MaxRedirectURIs, len(uris))
	}
	for i, u := range uris {
		if utf8.RuneCountInString(u) > MaxRedirectURILength {
			return r, invalid(fmt.Sprint(i), "Too big: expected string to have <=%d characters", MaxRedirectURILength)
		}
	}
	r.redirectURIs = uris

	if !update {
		for _, f := range []struct {
			key     string
			allowed []string
		}{{"grant_types", GrantTypes}, {"response_types", ResponseTypes}} {
			values, _, err := api.Get[[]string](b, f.key)
			if err != nil {
				return r, err
			}
			for i, v := range values {
				if !slices.Contains(f.allowed, v) {
					return r, invalid(fmt.Sprint(i), "Invalid option: expected one of %s", quoteList(f.allowed))
				}
			}
		}
		method, ok, err := api.Get[string](b, "token_endpoint_auth_method")
		switch {
		case err != nil:
			return r, err
		case !ok:
			method = "none"
		case !slices.Contains(TokenEndpointAuthMethods, method):
			return r, invalid("token_endpoint_auth_method", "Invalid option: expected one of %s", quoteList(TokenEndpointAuthMethods))
		}
		r.authMethod = method
	}

	for _, f := range []struct {
		key   string
		max   int
		value *string
	}{{"client_uri", MaxDeveloperURLLength, &r.clientURI}, {"logo_uri", MaxAvatarURLLength, &r.logoURI}} {
		v, ok, err := api.Get[string](b, f.key)
		if err != nil || !ok {
			if err != nil {
				return r, err
			}
			continue
		}
		if !isAbsoluteURL(v) {
			return r, invalid(f.key, "Invalid URL")
		}
		if utf8.RuneCountInString(v) > f.max {
			return r, invalid(f.key, "Too big: expected string to have <=%d characters", f.max)
		}
		*f.value = v
	}

	if !update {
		contacts, _, err := api.Get[[]string](b, "contacts")
		if err != nil {
			return r, err
		}
		for i, c := range contacts {
			if _, err := mail.ParseAddress(c); err != nil || strings.ContainsAny(c, "<> ") {
				return r, invalid(fmt.Sprint(i), "Invalid email address")
			}
		}
	}
	return r, nil
}

// quoteList formats enum values as zod does: "a"|"b".
func quoteList(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = `"` + v + `"`
	}
	return strings.Join(quoted, "|")
}

// isAbsoluteURL is zod's url check: a URL with a scheme and a host.
func isAbsoluteURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme != "" && u.Host != ""
}

// assertValidRedirectURIs rejects a registration with a redirect URI that
// may not be used.
func assertValidRedirectURIs(uris []string) error {
	for _, u := range uris {
		if !IsValidRedirectURI(u) {
			return errInvalidRedirectURI("Invalid redirect URI: " + u)
		}
	}
	return nil
}

// anonymousContext is the request's context for audit events, with no
// user behind them.
func anonymousContext(e *core.RequestEvent) context.Context {
	return reqctx.WithActor(e.Request.Context(), reqctx.Actor{IP: e.RealIP()})
}

// mcpEnabled is the team's MCP preference, which DCR and metadata document
// clients need.
func mcpEnabled(team *core.Record) bool {
	return policy.NewActor(nil, team).Preference("mcp") != false
}

// presentDCRClient is the client as RFC 7591 presents it. secret is shown
// at registration only, and token right after it is issued or rotated.
func (h *handlers) presentDCRClient(e *core.RequestEvent, team *core.Record, c Client, secret bool, token string) (map[string]any, error) {
	out := map[string]any{
		"client_id":                  c.ClientID(),
		"client_id_issued_at":        c.GetDateTime("createdAt").Time().Unix(),
		"redirect_uris":              c.RedirectURIs(),
		"client_name":                c.GetString("name"),
		"grant_types":                GrantTypes,
		"response_types":             ResponseTypes,
		"token_endpoint_auth_method": AuthMethodForClientType(c.GetString("clientType")),
	}
	if secret && c.IsConfidential() {
		s, err := c.Secret(h.deps.SecretKey)
		if err != nil {
			return nil, err
		}
		out["client_secret"] = s
		out["client_secret_expires_at"] = 0
	}
	if v := c.GetString("developerUrl"); v != "" {
		out["client_uri"] = v
	}
	if v := c.GetString("avatarUrl"); v != "" {
		out["logo_uri"] = v
	}
	if token != "" {
		out["registration_access_token"] = token
		out["registration_client_uri"] = auth.TeamURL(e, h.deps.Auth, team) + "/oauth/register/" + c.ClientID()
	}
	return out, nil
}

// scheduleLogoUpload copies the logo to file storage in the background.
func (h *handlers) scheduleLogoUpload(app core.App, c Client, logoURL string) error {
	return h.deps.Jobs.Enqueue(app, UploadLogoTask, map[string]any{"oauthClientId": c.Id, "logoUrl": logoURL})
}

// register registers a client for the workspace of the request's host.
func (h *handlers) register(e *core.RequestEvent) error {
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	in, err := readRegistration(b, false)
	if err != nil {
		return err
	}
	if h.cfg.DisableDCR {
		return api.NotFoundError()
	}
	if err := assertValidRedirectURIs(in.redirectURIs); err != nil {
		return err
	}
	team, err := auth.TeamForHost(e.App, h.deps.Auth, auth.RequestHost(e))
	if err != nil {
		return err
	}
	if team == nil || !mcpEnabled(team) {
		return api.NotFoundError()
	}

	name := in.name
	if name == "" {
		name = untitledClient
	}
	c, token, err := NewClient(e.App, h.deps.SecretKey, map[string]any{
		"name":         name,
		"redirectUris": in.redirectURIs,
		"clientType":   ClientTypeForAuthMethod(in.authMethod),
		"developerUrl": in.clientURI,
		"published":    false,
		"teamId":       team.Id,
	})
	if err != nil {
		return err
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		ctx := reqctx.WithEvent(anonymousContext(e), reqctx.EventOptions{})
		if err := tx.SaveWithContext(ctx, c.Record); err != nil {
			return err
		}
		if in.logoURI != "" {
			return h.scheduleLogoUpload(tx, c, in.logoURI)
		}
		return nil
	})
	if err != nil {
		return err
	}
	e.App.Logger().Info("OAuth client registered", "clientId", c.ClientID(), "redirectUris", in.redirectURIs, "teamId", team.Id)

	body, err := h.presentDCRClient(e, team, c, true, token)
	if err != nil {
		return err
	}
	return e.JSON(http.StatusCreated, body)
}

// registeredClient is registrationAuth: the client whose registration
// access token is the request's bearer token, which must be the client of
// the path.
func registeredClient(e *core.RequestEvent) (*Client, error) {
	header := e.Request.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return nil, api.AuthenticationError("Missing or invalid Authorization header")
	}
	token := strings.TrimPrefix(header, "Bearer ")
	if token == "" {
		return nil, api.AuthenticationError("Missing registration access token")
	}
	c, err := FindClientByRegistrationToken(e.App, token)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, api.AuthenticationError("Invalid registration access token")
	}
	if c.ClientID() != e.Request.PathValue("clientId") {
		return nil, api.AuthenticationError("Token does not match the specified client")
	}
	return c, nil
}

// clientTeam is the live workspace of a registered client.
func clientTeam(app core.App, c *Client) (*core.Record, error) {
	team, err := findLive(app, "teams", dbx.HashExp{"id": c.GetString("teamId")})
	if err != nil {
		return nil, err
	}
	if team == nil {
		return nil, api.NotFoundError()
	}
	return team, nil
}

// readRegistration answers RFC 7592 §2.1: the client's metadata, without
// its secret or registration access token.
func (h *handlers) readRegistration(e *core.RequestEvent) error {
	c, err := registeredClient(e)
	if err != nil {
		return err
	}
	team, err := clientTeam(e.App, c)
	if err != nil {
		return err
	}
	body, err := h.presentDCRClient(e, team, *c, false, "")
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, body)
}

// updateRegistration replaces the client's metadata (RFC 7592 §2.2) and
// rotates its registration access token. A new logo replaces the stored
// one when the background task has copied it.
func (h *handlers) updateRegistration(e *core.RequestEvent) error {
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	in, err := readRegistration(b, true)
	if err != nil {
		return err
	}
	c, err := registeredClient(e)
	if err != nil {
		return err
	}
	if err := assertValidRedirectURIs(in.redirectURIs); err != nil {
		return err
	}
	team, err := clientTeam(e.App, c)
	if err != nil {
		return err
	}

	c.Set("name", in.name)
	c.Set("redirectUris", in.redirectURIs)
	c.Set("developerUrl", in.clientURI)
	if in.logoURI == "" {
		c.Set("avatarUrl", "")
	}
	token := c.RotateRegistrationToken()
	err = e.App.RunInTransaction(func(tx core.App) error {
		ctx := reqctx.WithEvent(anonymousContext(e), reqctx.EventOptions{})
		if err := tx.SaveWithContext(ctx, c.Record); err != nil {
			return err
		}
		if in.logoURI != "" {
			return h.scheduleLogoUpload(tx, *c, in.logoURI)
		}
		return nil
	})
	if err != nil {
		return err
	}
	body, err := h.presentDCRClient(e, team, *c, false, token)
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, body)
}

// deleteRegistration deletes the client (RFC 7592 §2.3). Its grants are
// revoked by OAuthClientDeletedProcessor.
func (h *handlers) deleteRegistration(e *core.RequestEvent) error {
	c, err := registeredClient(e)
	if err != nil {
		return err
	}
	c.Set("deletedAt", types.NowDateTime())
	ctx := reqctx.WithEvent(anonymousContext(e), reqctx.EventOptions{Name: "delete", Data: map[string]any{"name": c.GetString("name")}})
	if err := e.App.SaveWithContext(ctx, c.Record); err != nil {
		return err
	}
	return e.NoContent(http.StatusNoContent)
}
