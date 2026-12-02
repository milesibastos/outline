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

// issuer is OAuthHelper.getIssuer: the request's origin when cloud hosted,
// so each workspace subdomain is its own issuer, and otherwise the origin
// of the URL setting, so a proxy that strips the port does not change it.
func (h *handlers) issuer(e *core.RequestEvent) string {
	if !h.deps.Auth.CloudHosted && h.deps.Auth.URL != "" {
		if u, err := url.Parse(h.deps.Auth.URL); err == nil && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
	}
	return api.RequestScheme(e) + "://" + e.Request.Host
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
