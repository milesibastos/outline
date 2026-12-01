// Command schemagen reads Outline's Postgres schema and writes the equivalent
// PocketBase collections as JSON, ready for core.App.ImportCollectionsByMarshaledJSON.
//
// It is run by hand against a database migrated to the latest Outline schema:
//
//	go run ./cmd/schemagen -dsn postgres://localhost/outline > migrations/outline_collections.json
//
// The mapping rules are documented in README.md.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"hash/crc32"
	"log"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// renamedColumns lists Outline columns whose names PocketBase reserves.
var renamedColumns = map[string]string{
	// "collectionId" is a reserved dynamic field on every PocketBase record.
	"collectionId": "outlineCollectionId",
}

// skippedTables are not part of the application schema.
var skippedTables = map[string]bool{"SequelizeMeta": true}

// Size limits for unbounded columns. PocketBase applies small defaults
// (5000 characters, 1MB of JSON) when these are left at zero.
const (
	unboundedTextMax = 100 << 20
	jsonMaxSize      = 50 << 20
)

const (
	uuidPattern         = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
	uuidV4Autogenerator = `[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`
)

type column struct {
	Name      string
	DataType  string
	UdtName   string
	MaxLength *int32
	Nullable  bool
}

type foreignKey struct {
	Table    string
	OnDelete string
}

type table struct {
	Name    string
	Columns []column
	FKs     map[string]foreignKey
	PK      []string
	Indexes []string
}

func main() {
	dsn := flag.String("dsn", "postgres://postgres@localhost:5432/outline", "Postgres connection string")
	flag.Parse()

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, *dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close(ctx)

	tables, err := loadTables(ctx, conn)
	if err != nil {
		log.Fatal(err)
	}
	enums, err := loadEnums(ctx, conn)
	if err != nil {
		log.Fatal(err)
	}

	collections := make([]map[string]any, 0, len(tables))
	for _, t := range tables {
		collections = append(collections, toCollection(t, enums))
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(collections); err != nil {
		log.Fatal(err)
	}
}

func loadTables(ctx context.Context, conn *pgx.Conn) ([]*table, error) {
	byName := map[string]*table{}

	rows, err := conn.Query(ctx, `
		SELECT table_name, column_name, data_type, udt_name, character_maximum_length, is_nullable = 'YES'
		FROM information_schema.columns
		WHERE table_schema = 'public'
		ORDER BY table_name, ordinal_position`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tn string
		var c column
		if err := rows.Scan(&tn, &c.Name, &c.DataType, &c.UdtName, &c.MaxLength, &c.Nullable); err != nil {
			return nil, err
		}
		if skippedTables[tn] {
			continue
		}
		t := byName[tn]
		if t == nil {
			t = &table{Name: tn, FKs: map[string]foreignKey{}}
			byName[tn] = t
		}
		t.Columns = append(t.Columns, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Single-column foreign keys become relation fields.
	rows, err = conn.Query(ctx, `
		SELECT src.relname, a.attname, dst.relname, c.confdeltype::text
		FROM pg_constraint c
		JOIN pg_class src ON src.oid = c.conrelid
		JOIN pg_class dst ON dst.oid = c.confrelid
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
		JOIN pg_namespace n ON n.oid = src.relnamespace
		WHERE c.contype = 'f' AND n.nspname = 'public' AND array_length(c.conkey, 1) = 1`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var src, col, dst, del string
		if err := rows.Scan(&src, &col, &dst, &del); err != nil {
			return nil, err
		}
		if t := byName[src]; t != nil {
			t.FKs[col] = foreignKey{Table: dst, OnDelete: del}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = conn.Query(ctx, `
		SELECT c.relname, a.attname
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		WHERE i.indisprimary AND n.nspname = 'public'
		ORDER BY c.relname, array_position(i.indkey, a.attnum)`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tn, col string
		if err := rows.Scan(&tn, &col); err != nil {
			return nil, err
		}
		if t := byName[tn]; t != nil {
			t.PK = append(t.PK, col)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = conn.Query(ctx, `
		SELECT tablename, indexdef FROM pg_indexes
		WHERE schemaname = 'public'
		  AND indexname NOT IN (
		    SELECT conname FROM pg_constraint WHERE contype = 'p'
		  )
		ORDER BY tablename, indexname`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tn, def string
		if err := rows.Scan(&tn, &def); err != nil {
			return nil, err
		}
		if t := byName[tn]; t != nil {
			t.Indexes = append(t.Indexes, def)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Tables with a composite primary key get a generated uuid "id", as
	// PocketBase requires one, and keep their key as a unique index.
	for _, t := range byName {
		if len(t.PK) > 1 {
			cols := make([]string, len(t.PK))
			for i, c := range t.PK {
				cols[i] = quote(fieldName(c))
			}
			t.Indexes = append(t.Indexes, fmt.Sprintf(
				`CREATE UNIQUE INDEX %s_pkey ON public.%s USING btree (%s)`,
				t.Name, quote(t.Name), strings.Join(cols, ", ")))
		}
	}

	out := make([]*table, 0, len(byName))
	for _, t := range byName {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func loadEnums(ctx context.Context, conn *pgx.Conn) (map[string][]string, error) {
	rows, err := conn.Query(ctx, `
		SELECT t.typname, e.enumlabel
		FROM pg_type t
		JOIN pg_enum e ON e.enumtypid = t.oid
		ORDER BY t.typname, e.enumsortorder`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	enums := map[string][]string{}
	for rows.Next() {
		var name, label string
		if err := rows.Scan(&name, &label); err != nil {
			return nil, err
		}
		enums[name] = append(enums[name], label)
	}
	return enums, rows.Err()
}

func collectionID(name string) string {
	return fmt.Sprintf("pbc_%d", crc32.ChecksumIEEE([]byte(name)))
}

func fieldID(kind, name string) string {
	return fmt.Sprintf("%s%d", kind, crc32.ChecksumIEEE([]byte(name)))
}

func fieldName(col string) string {
	if renamed, ok := renamedColumns[col]; ok {
		return renamed
	}
	return col
}

func quote(ident string) string {
	return `"` + ident + `"`
}

func toCollection(t *table, enums map[string][]string) map[string]any {
	fields := []map[string]any{{
		"id":                  "text3208210256",
		"name":                "id",
		"type":                "text",
		"system":              true,
		"primaryKey":          true,
		"required":            true,
		"min":                 36,
		"max":                 36,
		"pattern":             uuidPattern,
		"autogeneratePattern": uuidV4Autogenerator,
	}}

	nullable := map[string]bool{}
	for _, c := range t.Columns {
		nullable[fieldName(c.Name)] = c.Nullable
		if c.Name == "id" {
			continue
		}
		if f := toField(t, c, enums); f != nil {
			fields = append(fields, f)
		}
	}

	indexes := []string{}
	for _, def := range t.Indexes {
		if idx, ok := toIndex(def, nullable); ok {
			indexes = append(indexes, idx)
		} else {
			log.Printf("skipped index on %s: %s", t.Name, def)
		}
	}

	// All rules are nil, so only superusers can reach the records through
	// PocketBase's own API. Outline's permissions live in the Go handlers.
	return map[string]any{
		"id":         collectionID(t.Name),
		"name":       t.Name,
		"type":       "base",
		"system":     false,
		"fields":     fields,
		"indexes":    indexes,
		"listRule":   nil,
		"viewRule":   nil,
		"createRule": nil,
		"updateRule": nil,
		"deleteRule": nil,
	}
}

func toField(t *table, c column, enums map[string][]string) map[string]any {
	name := fieldName(c.Name)
	f := map[string]any{"name": name, "system": false, "hidden": false, "presentable": false}

	if fk, ok := t.FKs[c.Name]; ok {
		f["id"] = fieldID("relation", name)
		f["type"] = "relation"
		f["collectionId"] = collectionID(fk.Table)
		f["maxSelect"] = 1
		f["minSelect"] = 0
		f["cascadeDelete"] = fk.OnDelete == "c"
		f["required"] = !c.Nullable
		return f
	}

	switch c.DataType {
	case "uuid":
		f["id"] = fieldID("text", name)
		f["type"] = "text"
		f["max"] = 36
		f["pattern"] = uuidPattern
	case "character varying", "text":
		f["id"] = fieldID("text", name)
		f["type"] = "text"
		if c.MaxLength != nil {
			f["max"] = *c.MaxLength
		} else {
			f["max"] = unboundedTextMax
		}
	case "bytea":
		// Binary columns (Y.js state, encrypted secrets, passkey keys) are
		// stored base64 encoded.
		f["id"] = fieldID("text", name)
		f["type"] = "text"
		f["max"] = unboundedTextMax
	case "jsonb", "json", "ARRAY":
		f["id"] = fieldID("json", name)
		f["type"] = "json"
		f["maxSize"] = jsonMaxSize
	case "boolean":
		f["id"] = fieldID("bool", name)
		f["type"] = "bool"
	case "integer", "bigint", "smallint":
		f["id"] = fieldID("number", name)
		f["type"] = "number"
		f["onlyInt"] = true
	case "double precision", "numeric", "real":
		f["id"] = fieldID("number", name)
		f["type"] = "number"
	case "timestamp with time zone", "timestamp without time zone", "date":
		switch name {
		case "createdAt":
			f["id"] = fieldID("autodate", name)
			f["type"] = "autodate"
			f["onCreate"] = true
			f["onUpdate"] = false
		case "updatedAt":
			f["id"] = fieldID("autodate", name)
			f["type"] = "autodate"
			f["onCreate"] = true
			f["onUpdate"] = true
		default:
			f["id"] = fieldID("date", name)
			f["type"] = "date"
		}
	case "USER-DEFINED":
		values, ok := enums[c.UdtName]
		if !ok {
			log.Printf("skipped column %s.%s: unknown type %s", t.Name, c.Name, c.UdtName)
			return nil
		}
		f["id"] = fieldID("select", name)
		f["type"] = "select"
		f["values"] = values
		f["maxSelect"] = 1
	case "tsvector":
		// Full-text search is rebuilt on SQLite FTS5 separately.
		return nil
	default:
		log.Printf("skipped column %s.%s: unmapped type %s", t.Name, c.Name, c.DataType)
		return nil
	}
	return f
}

var (
	indexRe   = regexp.MustCompile(`^CREATE (UNIQUE )?INDEX (\S+) ON public\.(\S+) USING (\w+) \((.*?)\)(?: WHERE (.*))?$`)
	castRe    = regexp.MustCompile(`::[a-z_]+(?: (?:precision|varying))?(?:\[\])?`)
	anyRe     = regexp.MustCompile(`= ANY \(\(?ARRAY\[(.*?)\]\)?\)`)
	isNullRe  = regexp.MustCompile(`(\("?\w+"?\)|"?\w+"?) IS (NOT )?NULL`)
	identRe   = regexp.MustCompile(`"(\w+)"`)
	nullsRe   = regexp.MustCompile(` NULLS (FIRST|LAST)`)
	columnsRe = regexp.MustCompile(`^"?(\w+)"?(?: (?:ASC|DESC))?$`)
)

// toIndex translates a Postgres index definition into SQLite. PocketBase
// stores empty values as '' rather than NULL, so NULL checks become
// comparisons with '', and unique indexes skip rows where a nullable column
// is empty, matching Postgres, where NULLs never collide.
func toIndex(def string, nullable map[string]bool) (string, bool) {
	m := indexRe.FindStringSubmatch(def)
	if m == nil || m[4] != "btree" {
		return "", false
	}
	unique, name, tbl, cols, where := m[1] != "", m[2], m[3], m[5], m[6]

	cols = nullsRe.ReplaceAllString(cols, "")
	colList := []string{}
	for _, part := range strings.Split(cols, ",") {
		part = strings.TrimSpace(part)
		cm := columnsRe.FindStringSubmatch(part)
		if cm == nil {
			return "", false
		}
		colList = append(colList, cm[1])
	}

	conds := []string{}
	if where != "" {
		where = castRe.ReplaceAllString(where, "")
		where = anyRe.ReplaceAllString(where, "IN ($1)")
		where = isNullRe.ReplaceAllStringFunc(where, func(s string) string {
			sm := isNullRe.FindStringSubmatch(s)
			if sm[2] != "" {
				return sm[1] + " != ''"
			}
			return sm[1] + " = ''"
		})
		if strings.ContainsAny(where, "{}[]") {
			return "", false
		}
		conds = append(conds, where)
	}
	if unique {
		for _, c := range colList {
			cond := fmt.Sprintf(`"%s" != ''`, fieldName(c))
			if nullable[fieldName(c)] && !strings.Contains(where, cond) {
				conds = append(conds, cond)
			}
		}
	}

	out := "CREATE "
	if unique {
		out += "UNIQUE "
	}
	out += fmt.Sprintf("INDEX `%s` ON `%s` (%s)", strings.Trim(name, `"`), strings.Trim(tbl, `"`), cols)
	if len(conds) > 0 {
		out += " WHERE " + strings.Join(conds, " AND ")
	}
	out = identRe.ReplaceAllStringFunc(out, func(s string) string {
		return `"` + fieldName(strings.Trim(s, `"`)) + `"`
	})
	return out, true
}
