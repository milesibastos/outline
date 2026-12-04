package present

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// Import is presentImport. createdBy is the user who started the import.
func Import(imp, createdBy *core.Record) map[string]any {
	return map[string]any{
		"id":            imp.Id,
		"name":          imp.GetString("name"),
		"service":       imp.GetString("service"),
		"state":         imp.GetString("state"),
		"documentCount": imp.GetInt("documentCount"),
		"collectionId":  Nullable(imp.GetString("outlineCollectionId")),
		"documentId":    Nullable(imp.GetString("documentId")),
		"error":         Nullable(imp.GetString("error")),
		"createdBy":     User(createdBy),
		"createdById":   imp.GetString("createdById"),
		"createdAt":     Time(imp.GetDateTime("createdAt")),
		"updatedAt":     Time(imp.GetDateTime("updatedAt")),
	}
}
