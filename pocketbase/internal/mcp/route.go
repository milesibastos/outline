package mcp

import (
	"net/http"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// This file ports server/routes/mcp: the /mcp endpoint.

// userFlagMCP is UserFlag.MCP, set on users who used the MCP endpoint.
const userFlagMCP = "mcp"

// Register binds the /mcp endpoint. deps must already have its defaults
// applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	limit := api.RateLimit(1000, time.Hour, rateLimitKey)
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		// Bound for every method and path below /mcp, so clients probing
		// for transports that are not served (such as the legacy HTTP+SSE
		// endpoints) get a 404 instead of the app shell.
		for _, pattern := range []string{"/mcp", "/mcp/{path...}"} {
			se.Router.Any(pattern, h.serve).Bind(api.Envelope(), limit)
		}
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// rateLimitKey keys the rate limit by address and, for a bearer token, by
// credential, as the rateLimiter middleware does for API keys and OAuth
// tokens.
func rateLimitKey(e *core.RequestEvent) string {
	key := "mcp:ip:" + e.RealIP()
	if token, ok := strings.CutPrefix(e.Request.Header.Get("Authorization"), "Bearer "); ok {
		key += ":" + security.SHA256(token)
	}
	return key
}

func (h *handlers) serve(e *core.RequestEvent) error {
	if p := strings.TrimSuffix(e.Request.URL.Path, "/"); p != "/mcp" {
		return e.JSON(http.StatusNotFound, map[string]any{"error": "Not found. MCP requests must be sent to /mcp."})
	}
	switch e.Request.Method {
	case http.MethodPost:
	case http.MethodGet, http.MethodDelete:
		e.Response.Header().Set("Allow", "POST")
		return e.JSON(http.StatusMethodNotAllowed, map[string]any{"error": "Method not allowed. Use POST for MCP requests."})
	default:
		return e.JSON(http.StatusNotFound, map[string]any{"error": "Not found. MCP requests must be sent to /mcp."})
	}

	if err := h.authenticate(e); err != nil {
		return writeAPIError(e, err, h.deps.Auth)
	}
	user, team := auth.CurrentUser(e)
	if origin := e.Request.Header.Get("Origin"); origin != "" && !h.allowedOrigin(origin, team) {
		e.Response.Header().Set("Content-Type", "application/json")
		writeError(e.Response, http.StatusForbidden, nil, protocolError(codeConnectionClosed, "Invalid Origin: %s", origin))
		return nil
	}
	if !policy.MCPEnabled(team) {
		return writeAPIError(e, api.NotFoundError(), h.deps.Auth)
	}
	if err := markMCPUser(e.App, user); err != nil {
		return err
	}

	c := newCall(e, h.deps)
	s, err := c.server()
	if err != nil {
		return err
	}
	s.ServeHTTP(e.Response, e.Request)
	return nil
}

// authenticate is auth({ type: [MCP, OAUTH, API] }): OAuth access tokens
// and API keys only.
func (h *handlers) authenticate(e *core.RequestEvent) error {
	if err := auth.Authenticate(e, h.deps.Auth); err != nil {
		return err
	}
	if auth.CurrentAuthType(e) == auth.AuthTypeApp {
		return &api.Error{Status: http.StatusForbidden, ID: "authorization_error", Message: "Invalid authentication type"}
	}
	return nil
}

// allowedOrigin is validateOrigin: browser requests may only come from the
// app or the workspace's own subdomain or custom domain.
func (h *handlers) allowedOrigin(origin string, team *core.Record) bool {
	for _, allowed := range []string{h.deps.Auth.URL, auth.TeamURL(h.deps.Auth, team)} {
		if o := oauth.Origin(allowed); o != "" && o == origin {
			return true
		}
	}
	return false
}

// writeAPIError answers an error in the API's format. A 401 carries a
// WWW-Authenticate challenge pointing at the protected resource metadata,
// so clients can start authorization (RFC 9728, MCP authorization spec).
func writeAPIError(e *core.RequestEvent, err error, cfg auth.Config) error {
	ae := api.ToError(e, err)
	if ae.Status == http.StatusUnauthorized {
		e.Response.Header().Set("WWW-Authenticate", oauth.MCPBearerChallenge(oauth.Issuer(e, cfg)))
	}
	return e.JSON(ae.Status, map[string]any{"ok": false, "error": ae.ID, "status": ae.Status, "message": ae.Message})
}

// markMCPUser sets the user's MCP flag, saving only when it changes.
func markMCPUser(app core.App, user *core.Record) error {
	flags := map[string]int{}
	_ = user.UnmarshalJSONField("flags", &flags)
	if flags[userFlagMCP] == 1 {
		return nil
	}
	flags[userFlagMCP] = 1
	user.Set("flags", flags)
	return app.UnsafeWithoutHooks().Save(user)
}
