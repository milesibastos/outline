// Package mcp ports Outline's MCP server (server/mcp and
// server/routes/mcp): the /mcp endpoint, where AI clients authenticated
// with an OAuth access token (internal/oauth) or an API key call tools that
// read and change the workspace.
//
// The Node server builds on @modelcontextprotocol/server 2.4.0. This
// package implements the parts of the protocol that server uses, over
// Streamable HTTP and without sessions (transport.go): 2025-era clients
// initialize and are answered as a text/event-stream, and 2026-07-28
// clients send the per-request _meta envelope and are answered as JSON.
// Nothing the server offers changes during a request, so list change
// notifications are never sent and subscriptions/listen completes at once.
//
// A Server is built per request (call.server, createMcpServer), with only
// the tools the credential's scopes reach (AuthenticationHelper.canAccess).
// Tool inputs are described by Schema, which lists them as JSON Schema and
// validates arguments with zod's rules and messages. Tools that change the
// workspace, and most that read it, call the route of the API method they
// stand for through the server's router, as the MCP request (dispatch.go),
// so they share its policies, validation and side effects, and their
// changes are recorded with the "mcp" authentication type (auth.AsMCP);
// they reshape its answer as the Node tool does. Besides the tools, the
// server serves the outline://icons resource and the skills of the skills
// extension (SEP-2640), embedded from skills/, a copy of server/mcp/skills.
package mcp
