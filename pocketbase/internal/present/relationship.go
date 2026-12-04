package present

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// Relationship is presentRelationship: a link between two documents.
func Relationship(r *core.Record) map[string]any {
	return map[string]any{
		"id":                r.Id,
		"type":              r.GetString("type"),
		"documentId":        r.GetString("documentId"),
		"reverseDocumentId": r.GetString("reverseDocumentId"),
		"userId":            r.GetString("userId"),
		"createdAt":         Time(r.GetDateTime("createdAt")),
		"updatedAt":         Time(r.GetDateTime("updatedAt")),
	}
}
