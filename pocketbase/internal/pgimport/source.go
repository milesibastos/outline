package pgimport

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pocketbase/pocketbase/core"
)

// sourceColumn is a column of an Outline table in Postgres.
type sourceColumn struct {
	Name     string
	DataType string
}

// renamedColumns lists Outline columns whose names PocketBase reserves, as in
// cmd/schemagen.
var renamedColumns = map[string]string{
	core.FieldNameCollectionId: "outlineCollectionId",
}

func fieldName(column string) string {
	if renamed, ok := renamedColumns[column]; ok {
		return renamed
	}
	return column
}

// readSourceTables returns the columns of every Outline table, by table name.
func readSourceTables(ctx context.Context, tx pgx.Tx) (map[string][]sourceColumn, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.table_name, c.column_name, c.data_type
		FROM information_schema.columns c
		JOIN information_schema.tables t
		  ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE c.table_schema = 'public' AND c.table_name <> 'SequelizeMeta'
		  AND t.table_type = 'BASE TABLE'
		ORDER BY c.table_name, c.ordinal_position`)
	if err != nil {
		return nil, err
	}
	tables := map[string][]sourceColumn{}
	var table string
	var col sourceColumn
	_, err = pgx.ForEachRow(rows, []any{&table, &col.Name, &col.DataType}, func() error {
		tables[table] = append(tables[table], col)
		return nil
	})
	return tables, err
}

// selectExpr returns the expression that reads a column in the shape the
// importer expects: uuids, enums and JSON as text, arrays as JSON text.
// Search vectors are not copied, as FTS5 replaces them.
func selectExpr(c sourceColumn) (string, bool) {
	q := pgx.Identifier{c.Name}.Sanitize()
	switch c.DataType {
	case "tsvector":
		return "", false
	case "uuid", "USER-DEFINED", "json", "jsonb":
		return q + "::text", true
	case "ARRAY":
		return "to_jsonb(" + q + ")::text", true
	case "numeric":
		return q + "::float8", true
	}
	return q, true
}

// isJSON reports whether a column is read as JSON text by selectExpr.
func isJSON(c sourceColumn) bool {
	switch c.DataType {
	case "json", "jsonb", "ARRAY":
		return true
	}
	return false
}

// selectQuery reads the given columns of a table, ordered so that a copy is
// repeatable.
func selectQuery(table string, cols []sourceColumn, hasID bool) string {
	exprs := make([]string, len(cols))
	for i, c := range cols {
		exprs[i], _ = selectExpr(c)
	}
	q := fmt.Sprintf("SELECT %s FROM %s", strings.Join(exprs, ", "), pgx.Identifier{table}.Sanitize())
	if hasID {
		q += ` ORDER BY "id"`
	}
	return q
}
