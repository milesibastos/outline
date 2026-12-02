package present

import (
	"github.com/pocketbase/pocketbase/core"
)

// This file ports server/presenters/oauthClient.ts and
// oauthAuthentication.ts.

// OAuthClient is presentOAuthClient, for the admins who manage the client.
// secret is the decrypted client secret, included only when it is not
// empty: callers pass it only when the credential may manage clients.
func OAuthClient(c *core.Record, secret string) map[string]any {
	out := map[string]any{
		"id":            c.Id,
		"name":          c.GetString("name"),
		"description":   Nullable(c.GetString("description")),
		"developerName": Nullable(c.GetString("developerName")),
		"developerUrl":  Nullable(c.GetString("developerUrl")),
		"avatarUrl":     Nullable(c.GetString("avatarUrl")),
		"clientId":      c.GetString("clientId"),
		"clientType":    c.GetString("clientType"),
		"redirectUris":  oauthStrings(c, "redirectUris"),
		"published":     c.GetBool("published"),
		"lastActiveAt":  Time(c.GetDateTime("lastActiveAt")),
		"createdAt":     Time(c.GetDateTime("createdAt")),
		"updatedAt":     Time(c.GetDateTime("updatedAt")),
	}
	if secret != "" {
		out["clientSecret"] = secret
	}
	return out
}

// PublishedOAuthClient is presentPublishedOAuthClient, for users outside the
// client's workspace: only what the consent screen shows.
func PublishedOAuthClient(c *core.Record) map[string]any {
	if c == nil {
		return nil
	}
	return map[string]any{
		"name":          c.GetString("name"),
		"description":   Nullable(c.GetString("description")),
		"developerName": Nullable(c.GetString("developerName")),
		"developerUrl":  Nullable(c.GetString("developerUrl")),
		"avatarUrl":     Nullable(c.GetString("avatarUrl")),
		"clientId":      c.GetString("clientId"),
		"published":     c.GetBool("published"),
	}
}

// OAuthAuthentication is presentOAuthAuthentication, with its client.
func OAuthAuthentication(a, client *core.Record) map[string]any {
	return map[string]any{
		"id":            a.Id,
		"userId":        a.GetString("userId"),
		"oauthClientId": a.GetString("oauthClientId"),
		"oauthClient":   PublishedOAuthClient(client),
		"scope":         oauthStrings(a, "scope"),
		"lastActiveAt":  Time(a.GetDateTime("lastActiveAt")),
		"createdAt":     Time(a.GetDateTime("createdAt")),
	}
}

// oauthStrings reads a JSON list of strings, as [] when it is empty.
func oauthStrings(r *core.Record, field string) []string {
	out := []string{}
	_ = r.UnmarshalJSONField(field, &out)
	if out == nil {
		out = []string{}
	}
	return out
}
