package present

import "github.com/pocketbase/pocketbase/core"

// Comment is presentComment. users holds the comment's author and resolver
// by id. anchorText is included when set, as the presenter does with
// includeAnchorText for a comment that has marks in its document.
func Comment(c *core.Record, users map[string]*core.Record, anchorText *string) map[string]any {
	var resolvedBy any
	if u := users[c.GetString("resolvedById")]; u != nil {
		resolvedBy = User(u)
	}
	reactions := JSON(c, "reactions")
	if reactions == nil {
		reactions = []any{}
	}
	out := map[string]any{
		"id":              c.Id,
		"data":            JSON(c, "data"),
		"documentId":      c.GetString("documentId"),
		"parentCommentId": Nullable(c.GetString("parentCommentId")),
		"createdBy":       User(users[c.GetString("createdById")]),
		"createdById":     c.GetString("createdById"),
		"resolvedAt":      Time(c.GetDateTime("resolvedAt")),
		"resolvedBy":      resolvedBy,
		"resolvedById":    Nullable(c.GetString("resolvedById")),
		"createdAt":       Time(c.GetDateTime("createdAt")),
		"updatedAt":       Time(c.GetDateTime("updatedAt")),
		"reactions":       reactions,
	}
	if anchorText != nil {
		out["anchorText"] = *anchorText
	}
	return out
}

// Reaction is presentReaction, with the user who reacted.
func Reaction(r, user *core.Record) map[string]any {
	return map[string]any{
		"id":        r.Id,
		"emoji":     r.GetString("emoji"),
		"commentId": r.GetString("commentId"),
		"user":      User(user),
		"userId":    r.GetString("userId"),
		"createdAt": Time(r.GetDateTime("createdAt")),
		"updatedAt": Time(r.GetDateTime("updatedAt")),
	}
}

// CommentRecord is presentComment for a comments record outside a request,
// such as for a live update or a webhook: without anchor text, with its
// author and resolver read from the database.
func CommentRecord(app core.App, c *core.Record) (map[string]any, error) {
	users, err := ByID(app, "users", []string{c.GetString("createdById"), c.GetString("resolvedById")})
	if err != nil {
		return nil, err
	}
	return Comment(c, users, nil), nil
}
