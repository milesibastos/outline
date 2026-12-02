package oauth

import (
	"cmp"
	"net/http"
	"net/url"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// This file ports server/routes/discovery/mcp.ts: the authorization server
// (RFC 8414) and protected resource (RFC 9728) metadata documents.

func (h *handlers) issuer(e *core.RequestEvent) string { return Issuer(e, h.deps.Auth) }

// Issuer is OAuthHelper.getIssuer: the request's origin when cloud hosted,
// so each workspace subdomain is its own issuer, and otherwise the origin
// of the URL setting, so a proxy that strips the port does not change it.
func Issuer(e *core.RequestEvent, cfg auth.Config) string {
	if !cfg.CloudHosted && cfg.URL != "" {
		if u, err := url.Parse(cfg.URL); err == nil && u.Host != "" {
			return origin(u)
		}
	}
	return origin(&url.URL{Scheme: api.RequestScheme(e), Host: e.Request.Host})
}

// Origin is URL.origin for a URL string, or "" when it does not parse.
func Origin(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return origin(u)
}

// MCPBearerChallenge is OAuthHelper.mcpBearerChallenge: the
// WWW-Authenticate value of a 401 from the MCP endpoint, which points
// clients at the protected resource metadata and the scopes to request
// (RFC 6750 §3, RFC 9728 §5.1).
func MCPBearerChallenge(issuer string) string {
	return `Bearer resource_metadata="` + issuer + `/.well-known/oauth-protected-resource/mcp", scope="` + strings.Join(MCPScopes, " ") + `"`
}

// origin is URL.origin: the scheme and host, lowercased, without the
// scheme's default port, so an issuer configured as https://host:443 is
// https://host as in the Node server.
func origin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	if port := u.Port(); (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		host = strings.ToLower(u.Hostname())
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
	}
	return scheme + "://" + host
}

// discoveryTeam is the workspace of the request's host, and whether MCP is
// on for it. MCP counts as on when there is no workspace.
func (h *handlers) discoveryTeam(e *core.RequestEvent) (*core.Record, bool, error) {
	team, err := auth.TeamForHost(e.App, h.deps.Auth, auth.RequestHost(e))
	if err != nil {
		return nil, false, err
	}
	return team, team == nil || policy.MCPEnabled(team), nil
}

// authorizationServerMetadata is served only at the root, as the issuer has
// no path (RFC 8414 §3.1).
func (h *handlers) authorizationServerMetadata(e *core.RequestEvent) error {
	team, mcp, err := h.discoveryTeam(e)
	if err != nil {
		return err
	}
	origin := h.issuer(e)
	body := map[string]any{
		"issuer":                                     origin,
		"authorization_endpoint":                     origin + "/oauth/authorize",
		"token_endpoint":                             origin + "/oauth/token",
		"revocation_endpoint":                        origin + "/oauth/revoke",
		"client_id_metadata_document_supported":      mcp && !h.cfg.DisableCIMD,
		"response_types_supported":                   ResponseTypes,
		"response_modes_supported":                   []string{"query"},
		"grant_types_supported":                      GrantTypes,
		"token_endpoint_auth_methods_supported":      TokenEndpointAuthMethods,
		"revocation_endpoint_auth_methods_supported": TokenEndpointAuthMethods,
		"code_challenge_methods_supported":           []string{"S256"},
		"scopes_supported":                           MCPScopes,
	}

	// Registration needs a workspace, so the root domain offers metadata
	// documents instead.
	if !h.cfg.DisableDCR && team != nil && mcp {
		body["registration_endpoint"] = origin + "/oauth/register"
	}
	return e.JSON(http.StatusOK, body)
}

// protectedResourceMetadata names the resource at the path the document is
// requested at (RFC 9728 §3.3), and is not found when MCP is off.
func (h *handlers) protectedResourceMetadata(e *core.RequestEvent) error {
	_, mcp, err := h.discoveryTeam(e)
	if err != nil {
		return err
	}
	if !mcp {
		return e.NoContent(http.StatusNotFound)
	}
	origin := h.issuer(e)
	path := ""
	if strings.HasSuffix(e.Request.URL.Path, "/mcp") {
		path = "/mcp"
	}
	return e.JSON(http.StatusOK, map[string]any{
		"resource":                 origin + path,
		"resource_name":            cmp.Or(h.deps.Auth.AppName, "Outline"),
		"authorization_servers":    []string{origin},
		"scopes_supported":         MCPScopes,
		"bearer_methods_supported": []string{"header"},
	})
}
