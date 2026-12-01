// Command schemagen reads Outline's Postgres schema and writes the equivalent
// PocketBase collections as JSON, ready for core.App.ImportCollectionsByMarshaledJSON.
//
// It is run by hand against a database migrated to the latest Outline schema:
//
//	go run ./cmd/schemagen -dsn postgres://localhost/outline \
//	  -out migrations/outline_collections.json -defaults records/defaults.json
//
// The mapping rules are documented in the package comment of the module root
// (doc.go).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"hash/crc32"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/dbutils"
)

// renamedColumns lists Outline columns whose names PocketBase reserves.
var renamedColumns = map[string]string{
	// "collectionId" is a reserved dynamic field on every PocketBase record.
	core.FieldNameCollectionId: "outlineCollectionId",
}

// Size limits for unbounded columns. PocketBase applies small defaults
// (5000 characters, 1MB of JSON) when these are left at zero.
const (
	unboundedTextMax = 100 << 20
	jsonMaxSize      = 50 << 20
)

const (
	// nullableBoolMaxSize fits the JSON values true, false and null.
	nullableBoolMaxSize = 16
	uuidPattern         = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
	uuidV4Autogenerator = `[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`
)

type column struct {
	Table     string
	Name      string
	DataType  string
	UdtName   string
	MaxLength *int32
	Nullable  bool

	// Set when the column is a single-column foreign key. OnDelete is
	// pg_constraint.confdeltype: 'c' cascade, 'n' set null, 'a' no action...
	FKTable  *string
	OnDelete *string

	// The column's DEFAULT expression, if any.
	Default *string
}

type index struct {
	Table       string
	Name        string
	Unique      bool
	Method      string
	HasExprs    bool
	Columns     []string
	Descending  []bool
	Predicate   string
	IsPrimary   bool
	ColumnCount int
}

type enumValue struct {
	Type  string
	Label string
}

type checkConstraint struct {
	Table      string
	Name       string
	Definition string
}

func main() {
	dsn := flag.String("dsn", "postgres://postgres@localhost:5432/outline", "Postgres connection string")
	out := flag.String("out", "", "file to write the collections to, once generated; stdout if empty")
	defaultsOut := flag.String("defaults", "", "file to write the column defaults to, for the records package")
	flag.Parse()

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, *dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close(ctx)

	columns, err := query[column](ctx, conn, `
		SELECT c.table_name, c.column_name, c.data_type, c.udt_name,
		       c.character_maximum_length, c.is_nullable = 'YES',
		       fk.dst, fk.on_delete, c.column_default
		FROM information_schema.columns c
		LEFT JOIN (
		  SELECT src.relname AS src, a.attname AS col, dst.relname AS dst,
		         con.confdeltype::text AS on_delete
		  FROM pg_constraint con
		  JOIN pg_class src ON src.oid = con.conrelid
		  JOIN pg_class dst ON dst.oid = con.confrelid
		  JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = con.conkey[1]
		  WHERE con.contype = 'f' AND cardinality(con.conkey) = 1
		) fk ON fk.src = c.table_name AND fk.col = c.column_name
		JOIN information_schema.tables t
		  ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE c.table_schema = 'public' AND c.table_name <> 'SequelizeMeta'
		  -- Views (backlinks, collection_users, ...) are not collections.
		  AND t.table_type = 'BASE TABLE'
		ORDER BY c.table_name, c.ordinal_position`)
	if err != nil {
		log.Fatal(err)
	}

	indexes, err := query[index](ctx, conn, `
		SELECT t.relname, i.relname, ix.indisunique, am.amname, ix.indexprs IS NOT NULL,
		       ARRAY(
		         SELECT a.attname FROM unnest(ix.indkey::int2[]) WITH ORDINALITY k(attnum, ord)
		         JOIN pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k.attnum
		         ORDER BY k.ord),
		       ARRAY(SELECT (o & 1) = 1 FROM unnest(ix.indoption::int2[]) o),
		       COALESCE(pg_get_expr(ix.indpred, ix.indrelid), ''),
		       ix.indisprimary, ix.indnkeyatts
		FROM pg_index ix
		JOIN pg_class i ON i.oid = ix.indexrelid
		JOIN pg_class t ON t.oid = ix.indrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		JOIN pg_am am ON am.oid = i.relam
		WHERE n.nspname = 'public' AND t.relname <> 'SequelizeMeta'
		ORDER BY t.relname, i.relname`)
	if err != nil {
		log.Fatal(err)
	}

	enumRows, err := query[enumValue](ctx, conn, `
		SELECT t.typname, e.enumlabel
		FROM pg_type t
		JOIN pg_enum e ON e.enumtypid = t.oid
		ORDER BY t.typname, e.enumsortorder`)
	if err != nil {
		log.Fatal(err)
	}
	enums := map[string][]string{}
	for _, e := range enumRows {
		enums[e.Type] = append(enums[e.Type], e.Label)
	}

	// PocketBase collections cannot express CHECK constraints, so they are
	// enforced by the validators in the checks package instead. List them
	// so a new one is not missed.
	checks, err := query[checkConstraint](ctx, conn, `
		SELECT t.relname, con.conname, pg_get_constraintdef(con.oid)
		FROM pg_constraint con
		JOIN pg_class t ON t.oid = con.conrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE con.contype = 'c' AND n.nspname = 'public'
		ORDER BY t.relname, con.conname`)
	if err != nil {
		log.Fatal(err)
	}
	for _, c := range checks {
		log.Printf("CHECK constraint %s on %s must be enforced in Go: %s", c.Name, c.Table, c.Definition)
	}

	// Columns arrive ordered by table, so collections keep that order.
	var collections []*core.Collection
	byName := map[string]*core.Collection{}
	nullable := map[string]map[string]bool{}
	defaults := map[string]map[string]any{}
	for _, c := range columns {
		coll := byName[c.Table]
		if coll == nil {
			coll = newCollection(c.Table)
			byName[c.Table] = coll
			nullable[c.Table] = map[string]bool{}
			collections = append(collections, coll)
		}
		nullable[c.Table][fieldName(c.Name)] = c.Nullable
		if c.Name == "id" {
			continue
		}
		f := toField(c, enums)
		if f == nil {
			continue
		}
		coll.Fields.Add(f)
		if value, ok := defaultValue(c); ok {
			if defaults[c.Table] == nil {
				defaults[c.Table] = map[string]any{}
			}
			defaults[c.Table][f.GetName()] = value
		}
	}

	for _, idx := range indexes {
		coll := byName[idx.Table]
		if built, ok := toIndex(idx, nullable[idx.Table]); ok {
			coll.Indexes = append(coll.Indexes, built)
		} else if !idx.IsPrimary {
			log.Printf("skipped index %s on %s", idx.Name, idx.Table)
		}
	}

	// Encode in memory and write only once everything succeeded, so a failed
	// run never leaves a truncated file behind.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(collections); err != nil {
		log.Fatal(err)
	}
	if *out == "" {
		_, err = os.Stdout.Write(buf.Bytes())
	} else {
		err = os.WriteFile(*out, buf.Bytes(), 0o644)
	}
	if err != nil {
		log.Fatal(err)
	}

	if *defaultsOut != "" {
		data, err := json.MarshalIndent(defaults, "", "  ")
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(*defaultsOut, append(data, '\n'), 0o644); err != nil {
			log.Fatal(err)
		}
	}
}

// query runs sql and scans each row into T by column position.
func query[T any](ctx context.Context, conn *pgx.Conn, sql string) ([]T, error) {
	rows, err := conn.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}

// newCollection returns a base collection whose id is a uuid, as in Outline.
// All API rules stay nil, so only superusers can reach the records through
// PocketBase's own API; Outline's permissions live in the Go handlers.
func newCollection(name string) *core.Collection {
	coll := core.NewBaseCollection(name, collectionID(name))
	id := coll.Fields.GetByName(core.FieldNameId).(*core.TextField)
	id.Min = 36
	id.Max = 36
	id.Pattern = uuidPattern
	id.AutogeneratePattern = uuidV4Autogenerator
	return coll
}

// collectionID derives a collection's id from its table name, so
// regenerating keeps ids stable.
func collectionID(table string) string {
	return fmt.Sprintf("pbc_%d", crc32.ChecksumIEEE([]byte(table)))
}

func fieldName(col string) string {
	if renamed, ok := renamedColumns[col]; ok {
		return renamed
	}
	return col
}

func toField(c column, enums map[string][]string) core.Field {
	name := fieldName(c.Name)

	// PocketBase blanks an optional relation when its target is deleted, where
	// Postgres refuses the delete of a row that a NO ACTION or RESTRICT key
	// still points to. Such keys stay plain uuid text, so the id survives,
	// like who did what in the audit log.
	restrict := c.OnDelete != nil && (*c.OnDelete == "a" || *c.OnDelete == "r")
	if c.FKTable != nil && !(c.Nullable && restrict) {
		return &core.RelationField{
			Name:          name,
			CollectionId:  collectionID(*c.FKTable),
			MaxSelect:     1,
			CascadeDelete: *c.OnDelete == "c",
			Required:      !c.Nullable,
		}
	}

	switch c.DataType {
	case "uuid":
		return &core.TextField{Name: name, Max: 36, Pattern: uuidPattern}
	case "character varying", "text", "bytea":
		// Binary columns (Y.js state, encrypted secrets, passkey keys) are
		// stored base64 encoded.
		field := &core.TextField{Name: name, Max: unboundedTextMax}
		if c.MaxLength != nil {
			field.Max = int(*c.MaxLength)
		}
		return field
	case "jsonb", "json", "ARRAY":
		return &core.JSONField{Name: name, MaxSize: jsonMaxSize}
	case "boolean":
		if c.Nullable && c.Default == nil {
			// A bool field cannot hold NULL, which some columns use as a
			// third state (collections.commenting: null means the team
			// setting applies). JSON keeps null, true and false apart.
			return &core.JSONField{Name: name, MaxSize: nullableBoolMaxSize}
		}
		return &core.BoolField{Name: name}
	case "integer", "bigint", "smallint":
		return &core.NumberField{Name: name, OnlyInt: true}
	case "double precision", "numeric", "real":
		return &core.NumberField{Name: name}
	case "timestamp with time zone", "timestamp without time zone", "date":
		if name == "createdAt" || name == "updatedAt" {
			return &core.AutodateField{Name: name, OnCreate: true, OnUpdate: name == "updatedAt"}
		}
		return &core.DateField{Name: name}
	case "USER-DEFINED":
		if values, ok := enums[c.UdtName]; ok {
			return &core.SelectField{Name: name, Values: values, MaxSelect: 1}
		}
	case "tsvector":
		// Full-text search is rebuilt on SQLite FTS5 separately.
		return nil
	}
	log.Printf("skipped column %s.%s: unmapped type %s (%s)", c.Table, c.Name, c.DataType, c.UdtName)
	return nil
}

var stringDefaultRe = regexp.MustCompile(`^'((?:[^']|'')*)'::`)

// defaultValue translates a column's DEFAULT expression into the value a new
// record starts with. Generated ids, NULL and expressions such as now() have
// no value.
func defaultValue(c column) (any, bool) {
	if c.Default == nil || c.Name == "id" || strings.HasPrefix(*c.Default, "NULL::") {
		return nil, false
	}
	d := *c.Default
	if m := stringDefaultRe.FindStringSubmatch(d); m != nil {
		d = strings.ReplaceAll(m[1], "''", "'")
	}

	switch c.DataType {
	case "boolean":
		if d == "true" || d == "false" {
			return d == "true", true
		}
	case "integer", "bigint", "smallint", "double precision", "numeric", "real":
		if n, err := strconv.ParseFloat(d, 64); err == nil {
			return n, true
		}
	case "character varying", "text", "USER-DEFINED":
		if stringDefaultRe.MatchString(*c.Default) {
			return d, true
		}
	case "ARRAY":
		if strings.Contains(d, "ARRAY[]") {
			return []any{}, true
		}
	case "jsonb", "json":
		var value any
		if err := json.Unmarshal([]byte(d), &value); err == nil {
			return value, true
		}
	}
	log.Printf("skipped default of %s.%s: %s", c.Table, c.Name, *c.Default)
	return nil, false
}

var (
	castRe  = regexp.MustCompile(`::(?:"[^"]+"|[a-z_]+(?: (?:precision|varying|with(?:out)? time zone))?)(?:\[\])?`)
	anyRe   = regexp.MustCompile(`= ANY \(\(?ARRAY\[(.*?)\]\)?\)`)
	identRe = regexp.MustCompile(`"(\w+)"`)
	nullRep = strings.NewReplacer(" IS NOT NULL", " != ''", " IS NULL", " = ''")
)

// toIndex translates a Postgres btree index into SQLite. The primary key of
// a table with a composite key becomes a unique index, since PocketBase
// requires a single "id" primary key.
//
// PocketBase stores empty values as ” rather than NULL, so NULL checks
// become comparisons with ”, and unique indexes skip rows where a nullable
// column is empty, matching Postgres, where NULLs never collide.
func toIndex(idx index, nullable map[string]bool) (string, bool) {
	if idx.Method != "btree" || idx.HasExprs || (idx.IsPrimary && len(idx.Columns) == 1) {
		return "", false
	}

	name := idx.Name
	if idx.IsPrimary {
		name = idx.Table + "_pkey"
	}
	out := dbutils.Index{IndexName: name, TableName: idx.Table, Unique: idx.Unique}

	var conds []string
	if idx.Predicate != "" {
		where := castRe.ReplaceAllString(idx.Predicate, "")
		where = anyRe.ReplaceAllString(where, "IN ($1)")
		where = nullRep.Replace(where)
		if strings.ContainsAny(where, "{}[]") || strings.Contains(where, "::") {
			return "", false
		}
		conds = append(conds, identRe.ReplaceAllStringFunc(where, func(s string) string {
			return `"` + fieldName(strings.Trim(s, `"`)) + `"`
		}))
	}

	for i, col := range idx.Columns[:idx.ColumnCount] {
		col = fieldName(col)
		ic := dbutils.IndexColumn{Name: col}
		if idx.Descending[i] {
			ic.Sort = "DESC"
		}
		out.Columns = append(out.Columns, ic)

		if idx.Unique && nullable[col] && !strings.Contains(idx.Predicate, col+`" IS NOT NULL`) {
			conds = append(conds, fmt.Sprintf(`"%s" != ''`, col))
		}
	}
	out.Where = strings.Join(conds, " AND ")
	return out.Build(), true
}
