package present

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// View is presentView: a user's views of a document, with the user.
func View(v, user *core.Record) map[string]any {
	return map[string]any{
		"id":            v.Id,
		"documentId":    v.GetString("documentId"),
		"count":         v.GetInt("count"),
		"firstViewedAt": Time(v.GetDateTime("createdAt")),
		"lastViewedAt":  Time(v.GetDateTime("updatedAt")),
		"userId":        v.GetString("userId"),
		"user":          User(user),
	}
}
