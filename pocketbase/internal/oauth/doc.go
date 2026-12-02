// Package oauth ports Outline's OAuth provider, which lets third-party apps
// and MCP clients act for a user: the OAuth client and grant models
// (server/models/oauth), their policies and presenters, the
// oauthClients.* and oauthAuthentications.* API endpoints, the event
// processors that revoke grants when a client is deleted or unpublished,
// and the protocol routes of server/routes/oauth: /oauth/authorize,
// /oauth/token and /oauth/revoke (with the authorization code and refresh
// token grants of @node-oauth/oauth2-server), dynamic client registration
// at /oauth/register (RFC 7591 and 7592), and the /.well-known discovery
// documents. Clients may also be identified by a client ID metadata
// document (CIMD): an https client_id whose document is fetched, validated
// and cached, without redirects and never from a private address
// (internal/fetch). The logos of dynamic and metadata document clients are
// copied to file storage by UploadOAuthClientLogoTask, and their grants are
// revoked when a workspace turns MCP off (TeamUpdatedProcessor and
// RevokeDynamicOAuthClientsTask). Settings come from the OAUTH_* variables
// (ConfigFromEnv).
//
// Client secrets are encrypted with SECRET_KEY like the Node server's
// (internal/encrypted), so clients imported from Postgres keep working.
// Access, refresh and registration tokens and authorization codes are only
// stored as SHA-256 hashes. Access tokens are accepted by
// internal/auth's RequireUser.
package oauth
