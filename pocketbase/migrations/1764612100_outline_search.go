package migrations

import (
	"fmt"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

// This migration replaces Outline's Postgres full-text search with SQLite
// FTS5. See "Search" in the package documentation (doc.go) for the design
// and how to query it.

// searchIndex is the search setup for one collection.
type searchIndex struct {
	table string

	// columns are the indexed columns, each with the SQL that derives its
	// text from the collection's row "r". This SQL is written once, by
	// source(), which the content view and the triggers both read, so what
	// is indexed and what is removed always match.
	columns []searchColumn
	fts     []ftsTable
}

type searchColumn struct {
	// name is also the name of the table column that expr reads. The
	// triggers reindex a record when a column with an indexed column's name
	// changes, so expr must not read any other column of "r".
	name string
	expr string
}

type ftsTable struct {
	name     string
	tokenize string
	columns  []string
}

const (
	stemmed  = "porter unicode61 remove_diacritics 2"
	trigrams = "trigram"
)

var searchIndexes = []searchIndex{
	{
		table: "documents",
		columns: []searchColumn{
			// Weight A in Postgres.
			{"title", `coalesce("r"."title", '')`},

			// Weight C. Postgres joined the varchar[] with ' , '; here the
			// column is a json array. json_each() can't be used: FTS5 reads
			// the content view as "main"."_documents_search", and SQLite then
			// looks for a "main"."json_each" table, so the array is walked by
			// index instead.
			{"previousTitles", `coalesce((WITH RECURSIVE "i"("n") AS (SELECT 0 UNION ALL SELECT "n" + 1 FROM "i" WHERE "n" + 1 < json_array_length("r"."previousTitles")) SELECT group_concat(json_extract("r"."previousTitles", '$[' || "n" || ']'), ' , ') FROM "i" WHERE json_valid("r"."previousTitles") AND json_type("r"."previousTitles") = 'array'), '')`},

			// Weight D. Postgres indexed the first 1,000,000 characters (halved
			// until the tsvector fit); FTS5 has no such limit, but the cap is
			// kept so ranking and index size stay comparable.
			{"text", `substr(coalesce("r"."text", ''), 1, 1000000)`},
		},
		fts: []ftsTable{
			{"_documents_fts", stemmed, []string{"title", "previousTitles", "text"}},

			// Replaces documents_title_idx (gin_trgm_ops) for "title LIKE '%x%'".
			{"_documents_title_trgm", trigrams, []string{"title"}},
		},
	},
	{
		// Postgres still named this trigger after "atlases", the old name of
		// collections.
		table: "collections",
		columns: []searchColumn{
			{"name", `coalesce("r"."name", '')`},               // weight A
			{"description", `coalesce("r"."description", '')`}, // weight C
		},
		fts: []ftsTable{
			{"_collections_fts", stemmed, []string{"name", "description"}},
		},
	},
}

func (s searchIndex) ids() string  { return "_" + s.table + "_search_ids" }
func (s searchIndex) view() string { return "_" + s.table + "_search" }

func quoted(names []string) string {
	return `"` + strings.Join(names, `", "`) + `"`
}

// changed is a trigger WHEN clause that is true when any of the columns
// differs. UPDATE OF alone also fires when a column is written unchanged,
// which PocketBase does on every save.
func changed(columns []string) string {
	conds := make([]string, len(columns))
	for i, c := range columns {
		conds[i] = fmt.Sprintf(`old."%s" IS NOT new."%s"`, c, c)
	}
	return strings.Join(conds, " OR ")
}

// source is the query behind the content view: one row per record, with its
// search rowid, its id and the text of each indexed column.
func (s searchIndex) source() string {
	selects := make([]string, len(s.columns))
	for i, c := range s.columns {
		selects[i] = c.expr + ` AS "` + c.name + `"`
	}
	return fmt.Sprintf(`SELECT "m"."rid" AS "rid", "m"."id" AS "id", %s FROM "%s" "m" JOIN "%s" "r" ON "r"."id" = "m"."id"`,
		strings.Join(selects, ", "), s.ids(), s.table)
}

func (s searchIndex) upSQL() []string {
	stmts := []string{
		// FTS5 needs integer rowids, and the implicit rowids of PocketBase's
		// tables (text primary key) can change on VACUUM.
		fmt.Sprintf(`CREATE TABLE "%s" ("rid" INTEGER PRIMARY KEY, "id" TEXT NOT NULL UNIQUE)`, s.ids()),
		fmt.Sprintf(`CREATE VIEW "%s" AS %s`, s.view(), s.source()),

		// BEFORE INSERT and AFTER DELETE, so the map row exists while the
		// FTS triggers below run.
		fmt.Sprintf(`CREATE TRIGGER "%s_bi" BEFORE INSERT ON "%s" BEGIN INSERT INTO "%s" ("id") VALUES (new."id"); END`,
			s.ids(), s.table, s.ids()),
		fmt.Sprintf(`CREATE TRIGGER "%s_ad" AFTER DELETE ON "%s" BEGIN DELETE FROM "%s" WHERE "id" = old."id"; END`,
			s.ids(), s.table, s.ids()),

		// Index the records that already exist.
		fmt.Sprintf(`INSERT INTO "%s" ("id") SELECT "id" FROM "%s" ORDER BY "rowid"`, s.ids(), s.table),
	}

	for _, f := range s.fts {
		cols := quoted(f.columns)

		// External content tables are told what to remove with the 'delete'
		// command and the values that were indexed. BEFORE triggers read them
		// while the row still holds them. The triggers inline the view's query
		// instead of naming the view: PocketBase drops every view while it
		// switches a field between single and multiple values, and SQLite
		// refuses that ALTER TABLE if a trigger names a missing view.
		remove := fmt.Sprintf(`INSERT INTO "%s" ("%s", "rowid", %s) SELECT 'delete', "rid", %s FROM (%s) WHERE "id" = old."id";`,
			f.name, f.name, cols, cols, s.source())
		add := fmt.Sprintf(`INSERT INTO "%s" ("rowid", %s) SELECT "rid", %s FROM (%s) WHERE "id" = new."id";`,
			f.name, cols, cols, s.source())
		stmts = append(stmts,
			fmt.Sprintf(`CREATE VIRTUAL TABLE "%s" USING fts5(%s, content='%s', content_rowid='rid', tokenize='%s')`,
				f.name, cols, s.view(), f.tokenize),
			fmt.Sprintf(`CREATE TRIGGER "%s_ai" AFTER INSERT ON "%s" BEGIN %s END`, f.name, s.table, add),
			fmt.Sprintf(`CREATE TRIGGER "%s_bd" BEFORE DELETE ON "%s" BEGIN %s END`, f.name, s.table, remove),
			fmt.Sprintf(`CREATE TRIGGER "%s_bu" BEFORE UPDATE OF %s ON "%s" WHEN %s BEGIN %s END`,
				f.name, cols, s.table, changed(f.columns), remove),
			fmt.Sprintf(`CREATE TRIGGER "%s_au" AFTER UPDATE OF %s ON "%s" WHEN %s BEGIN %s END`,
				f.name, cols, s.table, changed(f.columns), add),
			fmt.Sprintf(`INSERT INTO "%s" ("%s") VALUES ('rebuild')`, f.name, f.name),
		)
	}
	return stmts
}

func (s searchIndex) downSQL() []string {
	var stmts []string
	for _, f := range s.fts {
		for _, t := range []string{"ai", "bd", "bu", "au"} {
			stmts = append(stmts, fmt.Sprintf(`DROP TRIGGER IF EXISTS "%s_%s"`, f.name, t))
		}
		stmts = append(stmts, fmt.Sprintf(`DROP TABLE IF EXISTS "%s"`, f.name))
	}
	return append(stmts,
		fmt.Sprintf(`DROP TRIGGER IF EXISTS "%s_bi"`, s.ids()),
		fmt.Sprintf(`DROP TRIGGER IF EXISTS "%s_ad"`, s.ids()),
		fmt.Sprintf(`DROP VIEW IF EXISTS "%s"`, s.view()),
		fmt.Sprintf(`DROP TABLE IF EXISTS "%s"`, s.ids()),
	)
}

func runSearchSQL(sql func(searchIndex) []string) func(core.App) error {
	return func(app core.App) error {
		return app.RunInTransaction(func(txApp core.App) error {
			for _, s := range searchIndexes {
				for _, stmt := range sql(s) {
					if _, err := txApp.DB().NewQuery(stmt).Execute(); err != nil {
						return fmt.Errorf("%w\n%s", err, stmt)
					}
				}
			}
			return nil
		})
	}
}

func init() {
	m.Register(runSearchSQL(searchIndex.upSQL), runSearchSQL(searchIndex.downSQL))
}
