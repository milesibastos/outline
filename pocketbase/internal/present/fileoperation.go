package present

import "github.com/pocketbase/pocketbase/core"

// FileOperation is presentFileOperation. name is the operation's display
// name, which callers derive from its collection, document or file.
func FileOperation(op *core.Record, name string, user *core.Record) map[string]any {
	return map[string]any{
		"id":           op.Id,
		"type":         op.GetString("type"),
		"format":       op.GetString("format"),
		"name":         name,
		"state":        op.GetString("state"),
		"error":        Nullable(op.GetString("error")),
		"size":         op.GetInt("size"),
		"collectionId": Nullable(op.GetString("outlineCollectionId")),
		"documentId":   Nullable(op.GetString("documentId")),
		"user":         User(user),
		"createdAt":    Time(op.GetDateTime("createdAt")),
		"updatedAt":    Time(op.GetDateTime("updatedAt")),
	}
}
