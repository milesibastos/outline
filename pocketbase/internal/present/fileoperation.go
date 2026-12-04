package present

import (
	"path"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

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

// FileOperations is presentFileOperation for each operation, with what the
// FileOperation default scope loads: the user, collection and document,
// deleted ones included.
func FileOperations(app core.App, ops []*core.Record) ([]map[string]any, error) {
	users, err := ByID(app, "users", fieldValues(ops, "userId"))
	if err != nil {
		return nil, err
	}
	collections, err := ByID(app, "collections", fieldValues(ops, "outlineCollectionId"))
	if err != nil {
		return nil, err
	}

	// The document only names an operation without a named collection.
	var documentIDs []string
	for _, op := range ops {
		if c := collections[op.GetString("outlineCollectionId")]; c == nil || c.GetString("name") == "" {
			documentIDs = append(documentIDs, op.GetString("documentId"))
		}
	}
	documents, err := ByID(app, "documents", documentIDs)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(ops))
	for i, op := range ops {
		name := FileOperationName(op, collections[op.GetString("outlineCollectionId")], documents[op.GetString("documentId")])
		out[i] = FileOperation(op, name, users[op.GetString("userId")])
	}
	return out, nil
}

// FileOperationName is the name presentFileOperation gives an operation:
// its collection's name, its document's display title, or its file's name.
// collection and document may be nil.
func FileOperationName(op, collection, document *core.Record) string {
	if collection != nil && collection.GetString("name") != "" {
		return collection.GetString("name")
	}
	if document != nil {
		return content.DisplayTitle(document)
	}

	// path.basename("") is "", where path.Base("") is ".".
	if key := op.GetString("key"); key != "" {
		return path.Base(key)
	}
	return ""
}

// FileOperationRecord is presentFileOperation for a file_operations record
// outside a request, such as for a live update or a webhook, with its
// collection, document and user read from the database, deleted ones
// included.
func FileOperationRecord(app core.App, op *core.Record) map[string]any {
	name := FileOperationName(op, Find(app, "collections", op.GetString("outlineCollectionId")), Find(app, "documents", op.GetString("documentId")))
	return FileOperation(op, name, Find(app, "users", op.GetString("userId")))
}
