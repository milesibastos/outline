// Package oauth ports Outline's OAuth provider, which lets third-party apps
// and MCP clients act for a user: the OAuth client and grant models
// (server/models/oauth), their policies and presenters, the
// oauthClients.* and oauthAuthentications.* API endpoints, and the event
// processors that revoke grants when a client is deleted or unpublished.
//
// Client secrets are encrypted with SECRET_KEY like the Node server's
// (internal/encrypted), so clients imported from Postgres keep working.
// Access, refresh and registration tokens and authorization codes are only
// stored as SHA-256 hashes. Access tokens are accepted by
// internal/auth's RequireUser.
package oauth
