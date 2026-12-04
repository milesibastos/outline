package pgimport

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/jackc/pgx/v5"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/schema"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Options configures an import.
type Options struct {
	// DSN is the connection string of Outline's Postgres database.
	DSN string

	// FilesDir is the root folder of Outline's local file storage
	// (FILE_STORAGE_LOCAL_ROOT_DIR). Its files are copied into PocketBase's
	// filesystem under FilesPrefix. Leave it empty when Outline stored files
	// in S3.
	FilesDir string

	// FilesPrefix is the folder for Outline's files in PocketBase's
	// filesystem, as files.Config.KeyPrefix.
	FilesPrefix string

	// AllowMissingColumns imports from a Postgres that lacks tables or
	// columns the collections have, leaving those collections empty and
	// those fields at their column's default, or empty without one. Without
	// it such a Postgres is refused: it was migrated by an older Outline,
	// whose newer migrations would have filled them.
	AllowMissingColumns bool

	// Log receives progress messages. Nil discards them.
	Log io.Writer
}

// TableCount is the number of rows of one table in Postgres and the number
// of records imported into its collection.
type TableCount struct {
	Table  string
	Source int64
	Target int64
}

// Report is what an import copied and what its verification found.
type Report struct {
	Tables []TableCount

	// Accounts created, provider identities linked to them, and workspace
	// users pointed at them.
	Accounts      int
	ExternalAuths int
	LinkedUsers   int

	// Files copied from Options.FilesDir, and attachment keys that have no
	// file in PocketBase's filesystem afterwards.
	FilesCopied  int
	MissingFiles []string

	// Warnings are differences that need a look but did not stop the import.
	Warnings []string

	// Problems are verification failures: the copy does not match Postgres,
	// or files could not be copied.
	Problems []string

	// Verified is true once verification ran to the end. Until then
	// Problems may be incomplete.
	Verified bool
}

// tablePlan is how one Outline table maps onto its collection.
type tablePlan struct {
	collection *core.Collection
	columns    []sourceColumn
	fields     []core.Field
	hasID      bool

	// defaults holds the Outline column defaults of the fields Postgres has
	// no column for (with --allow-missing-columns), as the migration that
	// added the column would have filled its rows.
	defaults map[string]any
}

func (t tablePlan) name() string { return t.collection.Name }

// Run copies an Outline Postgres database into app's PocketBase database and
// verifies the copy. The target collections must be empty. The records are
// written in one transaction, so a failed import leaves nothing behind;
// files are copied after it commits.
//
// Run returns an error when the import could not be done. Verification
// failures are reported in Report.Problems instead.
func Run(ctx context.Context, app core.App, opts Options) (*Report, error) {
	logw := opts.Log
	if logw == nil {
		logw = io.Discard
	}

	// Checked up front: once the records are in, the import cannot be run
	// again to copy the files.
	opts.FilesPrefix = strings.Trim(opts.FilesPrefix, "/")
	if opts.FilesDir != "" {
		dir, err := filesRoot(opts.FilesDir)
		if err != nil {
			return nil, fmt.Errorf("files: %w", err)
		}
		opts.FilesDir = dir
	}

	conn, err := pgx.Connect(ctx, opts.DSN)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)

	// One snapshot serves the copy and its verification, so both see the
	// same rows even if Outline is still writing.
	src, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer src.Rollback(ctx)

	tables, err := readSourceTables(ctx, src)
	if err != nil {
		return nil, err
	}
	r := &Report{}
	plans, err := planTables(app, tables, opts.AllowMissingColumns, r)
	if err != nil {
		return nil, err
	}
	if err := ensureEmpty(app, plans); err != nil {
		return nil, err
	}

	err = app.RunInTransaction(func(tx core.App) error {
		for _, t := range plans {
			start := time.Now()
			n, err := copyTable(ctx, src, tx, t)
			if err != nil {
				return fmt.Errorf("copy %s: %w", t.name(), err)
			}
			fmt.Fprintf(logw, "%-28s %9d rows  %s\n", t.name(), n, time.Since(start).Round(time.Millisecond))
		}
		if err := importAccounts(tx, r); err != nil {
			return fmt.Errorf("accounts: %w", err)
		}
		fmt.Fprintf(logw, "accounts: %d, identities: %d, users linked: %d\n", r.Accounts, r.ExternalAuths, r.LinkedUsers)
		return rebuildSearch(tx)
	})
	if err != nil {
		return nil, err
	}

	if opts.FilesDir != "" {
		copied, failed, err := copyFiles(app, opts.FilesDir, opts.FilesPrefix)
		r.FilesCopied = copied
		for _, f := range failed {
			r.problem("file %s", f)
		}
		if err != nil {
			return r, fmt.Errorf("files: %w", err)
		}
		fmt.Fprintf(logw, "files: %d copied, %d failed\n", copied, len(failed))
	}

	return r, verify(ctx, src, app, plans, opts, r)
}

// planTables maps each Outline table and column onto a collection and
// field. A table or column without a counterpart is an error, as its data
// would be lost. So is a collection without a table or a field without a
// column, unless allowMissing.
func planTables(app core.App, tables map[string][]sourceColumn, allowMissing bool, r *Report) ([]tablePlan, error) {
	// empty lists what Postgres lacks: "table <name>" or "column
	// <table>.<column>".
	var missing, empty []string
	defaulted := map[string]any{}
	var plans []tablePlan
	names := make([]string, 0, len(tables))
	for name := range tables {
		names = append(names, name)
	}
	slices.Sort(names)

	if len(names) == 0 {
		return nil, errors.New("Postgres has no tables in its current schema; is the DSN Outline's database, with its search_path if Outline uses DATABASE_SCHEMA?")
	}

	// A collection with no table is missing from Postgres, like a field with
	// no column below.
	collections, err := app.FindAllCollections(core.CollectionTypeBase)
	if err != nil {
		return nil, err
	}
	for _, c := range collections {
		if _, ok := tables[c.Name]; !ok && !c.System {
			empty = append(empty, "table "+c.Name)
		}
	}

	for _, name := range names {
		coll, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			missing = append(missing, "collection "+name)
			continue
		}
		t := tablePlan{collection: coll}
		mapped := map[string]bool{}
		for _, c := range tables[name] {
			if _, ok := selectExpr(c); !ok {
				continue
			}
			field := coll.Fields.GetByName(schema.FieldName(c.Name))
			if field == nil {
				missing = append(missing, "field "+name+"."+schema.FieldName(c.Name))
				continue
			}
			t.columns = append(t.columns, c)
			t.fields = append(t.fields, field)
			t.hasID = t.hasID || c.Name == core.FieldNameId
			mapped[field.GetName()] = true
		}
		for _, f := range coll.Fields {
			// The id of a table without one (group_users) is generated.
			if mapped[f.GetName()] || f.GetName() == core.FieldNameId || filledByImport[name+"."+f.GetName()] {
				continue
			}
			column := "column " + name + "." + schema.ColumnName(f.GetName())
			empty = append(empty, column)
			if value, ok := records.Default(name, f.GetName()); ok {
				if t.defaults == nil {
					t.defaults = map[string]any{}
				}
				t.defaults[f.GetName()] = value
				defaulted[column] = value
			}
		}
		plans = append(plans, t)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("Postgres has data with nowhere to go (is the PocketBase schema behind Outline's?): %s", strings.Join(missing, ", "))
	}
	if len(empty) > 0 && !allowMissing {
		return nil, fmt.Errorf("Postgres has no %s: migrate it with this version's Outline first, or pass --allow-missing-columns to import without them", strings.Join(empty, ", "))
	}
	for _, e := range empty {
		if value, ok := defaulted[e]; ok {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s is not in Postgres; its values are Outline's default, %v", e, value))
			continue
		}
		if strings.HasPrefix(e, "table ") {
			r.Warnings = append(r.Warnings, e+" is not in Postgres; its collection stays empty")
			continue
		}
		r.Warnings = append(r.Warnings, e+" is not in Postgres; its values stay empty")
	}
	return plans, nil
}

// filledByImport lists the fields that have no Postgres column because the
// import fills them itself.
var filledByImport = map[string]bool{
	"users.accountId": true, // see importAccounts
}

// ensureEmpty refuses to import into collections that already hold records,
// so an import never mixes with existing data or runs twice.
func ensureEmpty(app core.App, plans []tablePlan) error {
	names := []string{auth.AccountsCollection}
	for _, t := range plans {
		names = append(names, t.name())
	}
	var nonEmpty []string
	for _, name := range names {
		n, err := countRecords(app.DB(), name)
		if err != nil {
			return err
		}
		if n > 0 {
			nonEmpty = append(nonEmpty, fmt.Sprintf("%s (%d)", name, n))
		}
	}
	if len(nonEmpty) > 0 {
		return fmt.Errorf("import into an empty database; these collections have records: %s", strings.Join(nonEmpty, ", "))
	}
	return nil
}

func countRecords(db dbx.Builder, table string) (int64, error) {
	var n int64
	err := db.Select("COUNT(*)").From(table).Row(&n)
	return n, err
}

// copyTable streams a table's rows into its collection. Records are built
// with the collection's fields, so values are normalized as PocketBase
// stores them, and inserted directly: there is no validation, as Postgres
// already enforced the constraints, and no hooks, so createdAt and
// updatedAt keep their values.
func copyTable(ctx context.Context, src pgx.Tx, tx core.App, t tablePlan) (int64, error) {
	rows, err := src.Query(ctx, selectQuery(t.name(), t.columns, t.hasID))
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var insert *dbx.Query
	var cols, keys []string
	var params dbx.Params
	var n int64
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return n, err
		}
		record := core.NewRecord(t.collection)
		for name, value := range t.defaults {
			record.Set(name, value)
		}
		for i, v := range values {
			if v == nil {
				continue
			}

			// SetRaw, as Set ignores autodate fields (createdAt, updatedAt).
			f := t.fields[i]
			prepared, err := f.PrepareValue(record, convert(t.name(), t.columns[i], v))
			if err != nil {
				return n, fmt.Errorf("%s.%s: %w", t.name(), f.GetName(), err)
			}
			record.SetRaw(f.GetName(), prepared)
		}
		autogenerate(record)
		data, err := record.DBExport(tx)
		if err != nil {
			return n, err
		}

		if insert == nil {
			cols = make([]string, 0, len(data))
			for c := range data {
				cols = append(cols, c)
			}
			slices.Sort(cols)
			keys = make([]string, len(cols))
			for i := range cols {
				keys[i] = fmt.Sprintf("p%d", i)
			}
			params = make(dbx.Params, len(cols))
			insert = tx.DB().NewQuery(insertSQL(t.name(), cols, keys)).Prepare()
			defer insert.Close()
		}
		for i, c := range cols {
			params[keys[i]] = data[c]
		}
		if _, err := insert.Bind(params).Execute(); err != nil {
			return n, fmt.Errorf("record %s: %w", record.Id, err)
		}
		n++
	}
	return n, rows.Err()
}

func insertSQL(table string, cols, keys []string) string {
	quoted := make([]string, len(cols))
	params := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = "[[" + c + "]]"
		params[i] = "{:" + keys[i] + "}"
	}
	return fmt.Sprintf("INSERT INTO {{%s}} (%s) VALUES (%s)", table, strings.Join(quoted, ", "), strings.Join(params, ", "))
}

// binaryEncodings lists binary columns that the Go server reads in another
// encoding than standard base64.
var binaryEncodings = map[string]*base64.Encoding{
	// internal/auth's passkey sign-in reads the COSE public key as base64url
	// without padding, like the credential id.
	"user_passkeys.credentialPublicKey": base64.RawURLEncoding,
}

// binaryEncoding returns the encoding a binary column is stored in.
func binaryEncoding(table, column string) *base64.Encoding {
	if enc, ok := binaryEncodings[table+"."+column]; ok {
		return enc
	}
	return base64.StdEncoding
}

// convert turns a value read by selectQuery into what the field expects:
// JSON text stays raw JSON and binary columns are base64 encoded (see
// binaryEncoding).
func convert(table string, c sourceColumn, v any) any {
	if isJSON(c) {
		if s, ok := v.(string); ok {
			return types.JSONRaw(s)
		}
	}
	if b, ok := v.([]byte); ok {
		return binaryEncoding(table, c.Name).EncodeToString(b)
	}
	return v
}

// autogenerate fills empty fields that PocketBase would generate on save,
// such as the id of a group_users record.
func autogenerate(record *core.Record) {
	for _, f := range record.Collection().Fields {
		if tf, ok := f.(*core.TextField); ok && tf.AutogeneratePattern != "" && record.GetString(tf.Name) == "" {
			record.Set(tf.Name+":autogenerate", "")
		}
	}
}

// rebuildSearch rebuilds every FTS5 index from its content. The triggers
// already indexed the copied rows; the rebuild makes sure the index matches
// what the tables hold.
func rebuildSearch(tx core.App) error {
	names, err := ftsTables(tx.DB())
	if err != nil {
		return err
	}
	for _, name := range names {
		q := fmt.Sprintf("INSERT INTO {{%s}} ([[%s]]) VALUES ('rebuild')", name, name)
		if _, err := tx.DB().NewQuery(q).Execute(); err != nil {
			return fmt.Errorf("rebuild %s: %w", name, err)
		}
	}
	return nil
}

func ftsTables(db dbx.Builder) ([]string, error) {
	var names []string
	err := db.NewQuery(`SELECT name FROM sqlite_master
		WHERE type = 'table' AND sql LIKE 'CREATE VIRTUAL TABLE%USING fts5%'
		ORDER BY name`).Column(&names)
	if err == nil && len(names) == 0 {
		err = errors.New("no FTS5 tables found; are the search migrations applied?")
	}
	return names, err
}
