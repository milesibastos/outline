package mcp

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/users"
)

// This file ports server/routes/mcp: the /mcp endpoint.

// Register binds the /mcp endpoint. deps must already have its defaults
// applied (service.Deps.WithDefaults); filesConfig signs attachment URLs.
func Register(app core.App, deps service.Deps, filesConfig files.Config) {
	h := &handlers{deps: deps, files: filesConfig}

	// As the rateLimiter middleware, a request with an API key or OAuth
	// token counts against its address and the credential, so neither a new
	// token nor a new address gets a fresh allowance.
	limits := []*hook.Handler[*core.RequestEvent]{api.Envelope(), endpointOnly(api.RateLimit(1000, time.Hour, auth.RateLimitIdentifiers(deps.Auth)))}

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		// Tools call API routes through the router, built once every route
		// is bound.
		h.mux = sync.OnceValues(se.Router.BuildMux)

		// Bound for every method and path below /mcp, so clients probing
		// for transports that are not served (such as the legacy HTTP+SSE
		// endpoints) get a 404 instead of the app shell.
		for _, pattern := range []string{"/mcp", "/mcp/{path...}"} {
			se.Router.Any(pattern, h.serve).Bind(limits...)
		}
		return se.Next()
	})
}

type handlers struct {
	deps  service.Deps
	files files.Config
	mux   func() (http.Handler, error)
}

// endpointOnly applies a rate limit to /mcp only, not to the 404 answers
// below it, which the Node server serves with the default limit. As there,
// every method of /mcp counts against the endpoint's limit.
func endpointOnly(limit *hook.Handler[*core.RequestEvent]) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id:       limit.Id,
		Priority: limit.Priority,
		Func: func(e *core.RequestEvent) error {
			if strings.TrimSuffix(e.Request.URL.Path, "/") != "/mcp" {
				return e.Next()
			}
			return limit.Func(e)
		},
	}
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
		return h.challenge(e, err)
	}
	user, team := auth.CurrentUser(e)
	if origin := e.Request.Header.Get("Origin"); origin != "" && !h.allowedOrigin(origin, team) {
		e.Response.Header().Set("Content-Type", "application/json")
		writeError(e.Response, http.StatusForbidden, nil, protocolError(codeConnectionClosed, "Invalid Origin: %s", origin))
		return nil
	}
	if !policy.MCPEnabled(team) {
		return api.NotFoundError()
	}
	if err := markMCPUser(e.App, user); err != nil {
		return err
	}

	c := newCall(e, h.deps, h.files, h.mux)
	s, err := c.server()
	if err != nil {
		// As the route's catch: anything that fails here is unexpected, and
		// is answered as a JSON-RPC internal error.
		e.App.Logger().Error("MCP request handling failed", "path", e.Request.URL.Path, "error", err)
		writeError(e.Response, http.StatusInternalServerError, nil, protocolError(codeInternalError, "Internal server error"))
		return nil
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
	if err := auth.CheckAuthType(e, auth.AuthTypeAPI, auth.AuthTypeOAuth); err != nil {
		return err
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

// challenge adds a WWW-Authenticate challenge pointing at the protected
// resource metadata to a 401, so clients can start authorization (RFC 9728,
// MCP authorization spec). The envelope answers the error.
func (h *handlers) challenge(e *core.RequestEvent, err error) error {
	if ae := api.KnownError(err); ae != nil && ae.Status == http.StatusUnauthorized {
		e.Response.Header().Set("WWW-Authenticate", oauth.MCPBearerChallenge(oauth.Issuer(e, h.deps.Auth)))
	}
	return err
}

// markMCPUser sets the user's MCP flag, writing only when it changes. Only
// the flag is written, with json_set, so changes to the user saved since it
// was loaded for this request (a new role, a suspension) are kept.
func markMCPUser(app core.App, user *core.Record) error {
	if !users.SetFlag(user, users.FlagMCP, true) {
		return nil
	}
	_, err := app.NonconcurrentDB().NewQuery(`UPDATE {{` + user.TableName() + `}} SET [[flags]] = json_set(
		CASE WHEN json_valid([[flags]]) AND json_type([[flags]]) = 'object' THEN [[flags]] ELSE '{}' END,
		{:path}, 1) WHERE [[id]] = {:id}`).
		Bind(dbx.Params{"path": "$." + users.FlagMCP, "id": user.Id}).
		Execute()
	return err
}
