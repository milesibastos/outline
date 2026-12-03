package present

import (
	"path"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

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

// FileOperationRecord is presentFileOperation for a file_operations record
// outside a request, such as for a live update or a webhook, with its
// collection, document and user read from the database, deleted ones
// included. The name is the collection's name, the document's display
// title, or the file's base name.
func FileOperationRecord(app core.App, op *core.Record) map[string]any {
	find := func(collection, id string) *core.Record {
		if id == "" {
			return nil
		}
		rec, _ := app.FindRecordById(collection, id)
		return rec
	}
	var name string
	if c := find("collections", op.GetString("outlineCollectionId")); c != nil && c.GetString("name") != "" {
		name = c.GetString("name")
	} else if d := find("documents", op.GetString("documentId")); d != nil {
		name = content.DisplayTitle(d)
	} else if key := op.GetString("key"); key != "" {
		// path.basename("") is "", where path.Base("") is ".".
		name = path.Base(key)
	}
	return FileOperation(op, name, find("users", op.GetString("userId")))
}
