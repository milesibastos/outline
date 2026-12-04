// Package schema holds the rules shared by the tools that map Outline's
// Postgres schema onto PocketBase: cmd/schemagen, which generates the
// collections, and internal/pgimport, which copies the data into them.
package schema

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// renamedColumns lists Outline columns whose names PocketBase reserves.
var renamedColumns = map[string]string{
	// "collectionId" is a reserved dynamic field on every PocketBase record.
	core.FieldNameCollectionId: "outlineCollectionId",
}

// FieldName returns the name of the PocketBase field that holds an Outline
// column.
func FieldName(column string) string {
	if renamed, ok := renamedColumns[column]; ok {
		return renamed
	}
	return column
}

// ColumnName returns the name of the Outline column that a PocketBase field
// holds, undoing FieldName.
func ColumnName(field string) string {
	for column, renamed := range renamedColumns {
		if renamed == field {
			return column
		}
	}
	return field
}
