package migrations

import (
	"fmt"
	"strings"

	"github.com/pocketbase/pocketbase/core"
	m "github.com/pocketbase/pocketbase/migrations"
)

// This migration replaces Outline's Postgres full-text search (the
// "searchVector" tsvector columns, their triggers and GIN indexes, and the
// trigram index on document titles) with SQLite FTS5. See "Search" in
// README.md for how to query it.
//
// For each searched collection it creates:
//
//   - _<name>_search_ids: maps each record id to a stable integer rowid.
//     FTS5 needs integer rowids, and the rowids of PocketBase's own tables
//     (which have a text primary key) can change on VACUUM.
//   - _<name>_search: a view that joins that map to the collection and
//     shapes the indexed text. The FTS5 tables use it as external content,
//     so the text is not stored twice and snippet() and highlight() work.
//   - _<name>_fts: the FTS5 index, with Porter stemming like Postgres's
//     'english' configuration.
//   - triggers that keep the index in step with inserts, updates and deletes.
//
// documents also gets _documents_title_trgm, a trigram index on titles that
// replaces documents_title_idx (gin_trgm_ops) for "title LIKE '%x%'".

// searchIndex describes one FTS5 index over a collection.
type searchIndex struct {
	table string
	// columns are the indexed columns in order, each with the SQL expression
	// that derives it from a row of the collection, written with "{r}" for
	// the row (new, old or the joined table alias).
	columns []searchColumn
	// trigram, when set, names the one column that also gets a trigram index.
	trigram string
}

type searchColumn struct {
	name string
	expr string
}

var searchIndexes = []searchIndex{
	{
		table: "documents",
		columns: []searchColumn{
			// Weight A in Postgres.
			{"title", `coalesce({r}."title", '')`},
			// Weight C. Postgres joined the varchar[] with ' , '; here the
			// column is a json array. json_each() can't be used: FTS5 reads
			// the content view as "main"."_documents_search", and SQLite then
			// looks for a "main"."json_each" table, so the array is walked by
			// index instead.
			{"previousTitles", `coalesce((WITH RECURSIVE "i"("n") AS (SELECT 0 UNION ALL SELECT "n" + 1 FROM "i" WHERE "n" + 1 < json_array_length({r}."previousTitles")) SELECT group_concat(json_extract({r}."previousTitles", '$[' || "n" || ']'), ' , ') FROM "i" WHERE json_valid({r}."previousTitles") AND json_type({r}."previousTitles") = 'array'), '')`},
			// Weight D. Postgres indexed the first 1,000,000 characters (halved
			// until the tsvector fit); FTS5 has no such limit, but the cap is
			// kept so ranking and index size stay comparable.
			{"text", `substr(coalesce({r}."text", ''), 1, 1000000)`},
		},
		trigram: "title",
	},
	{
		// Outline's trigger and function are still named after "atlases",
		// the old name of collections.
		table: "collections",
		columns: []searchColumn{
			{"name", `coalesce({r}."name", '')`},               // weight A
			{"description", `coalesce({r}."description", '')`}, // weight C
		},
	},
}

func (s searchIndex) idsTable() string { return "_" + s.table + "_search_ids" }
func (s searchIndex) view() string     { return "_" + s.table + "_search" }
func (s searchIndex) fts() string      { return "_" + s.table + "_fts" }
func (s searchIndex) trgm() string     { return "_" + s.table + "_" + s.trigram + "_trgm" }

func (s searchIndex) ftsTables() []string {
	tables := []string{s.fts()}
	if s.trigram != "" {
		tables = append(tables, s.trgm())
	}
	return tables
}

// ftsColumns returns the columns of an FTS table.
func (s searchIndex) ftsColumns(fts string) []searchColumn {
	if fts == s.trgm() {
		for _, c := range s.columns {
			if c.name == s.trigram {
				return []searchColumn{c}
			}
		}
	}
	return s.columns
}

func names(cols []searchColumn) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = `"` + c.name + `"`
	}
	return strings.Join(out, ", ")
}

func exprs(cols []searchColumn, row string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = strings.ReplaceAll(c.expr, "{r}", row)
	}
	return strings.Join(out, ", ")
}

// ridFor looks up the integer rowid of a record id.
func (s searchIndex) ridFor(id string) string {
	return fmt.Sprintf(`(SELECT "rid" FROM "%s" WHERE "id" = %s)`, s.idsTable(), id)
}

func (s searchIndex) upSQL() []string {
	stmts := []string{
		fmt.Sprintf(`CREATE TABLE "%s" ("rid" INTEGER PRIMARY KEY, "id" TEXT NOT NULL UNIQUE)`, s.idsTable()),
		fmt.Sprintf(`CREATE VIEW "%s" AS SELECT "m"."rid" AS "rid", "m"."id" AS "id", %s FROM "%s" "m" JOIN "%s" "r" ON "r"."id" = "m"."id"`,
			s.view(), aliased(s.columns, `"r"`), s.idsTable(), s.table),
		fmt.Sprintf(`CREATE VIRTUAL TABLE "%s" USING fts5(%s, content='%s', content_rowid='rid', tokenize='porter unicode61 remove_diacritics 2')`,
			s.fts(), names(s.columns), s.view()),
	}
	if s.trigram != "" {
		stmts = append(stmts, fmt.Sprintf(
			`CREATE VIRTUAL TABLE "%s" USING fts5("%s", content='%s', content_rowid='rid', tokenize='trigram')`,
			s.trgm(), s.trigram, s.view()))
	}

	var insertNew, deleteOld []string
	for _, fts := range s.ftsTables() {
		cols := s.ftsColumns(fts)
		insertNew = append(insertNew, fmt.Sprintf(
			`INSERT INTO "%s" ("rowid", %s) VALUES (%s, %s);`,
			fts, names(cols), s.ridFor("new.id"), exprs(cols, "new")))
		// External content tables are told what to remove with the
		// 'delete' command, which must be given the values that were
		// indexed; the old row and the shared expressions give exactly that.
		deleteOld = append(deleteOld, fmt.Sprintf(
			`INSERT INTO "%s" ("%s", "rowid", %s) VALUES ('delete', %s, %s);`,
			fts, fts, names(cols), s.ridFor("old.id"), exprs(cols, "old")))
	}

	updateOf := make([]string, len(s.columns))
	for i, c := range s.columns {
		updateOf[i] = `"` + c.name + `"`
	}

	stmts = append(stmts,
		fmt.Sprintf(`CREATE TRIGGER "%s_ai" AFTER INSERT ON "%s" BEGIN INSERT INTO "%s" ("id") VALUES (new.id); %s END`,
			s.fts(), s.table, s.idsTable(), strings.Join(insertNew, " ")),
		fmt.Sprintf(`CREATE TRIGGER "%s_ad" AFTER DELETE ON "%s" BEGIN %s DELETE FROM "%s" WHERE "id" = old.id; END`,
			s.fts(), s.table, strings.Join(deleteOld, " "), s.idsTable()),
		// Like the Postgres trigger, only changes to the indexed columns
		// reindex the row. Record ids never change in Outline.
		fmt.Sprintf(`CREATE TRIGGER "%s_au" AFTER UPDATE OF %s ON "%s" BEGIN %s %s END`,
			s.fts(), strings.Join(updateOf, ", "), s.table, strings.Join(deleteOld, " "), strings.Join(insertNew, " ")),
		// Index the records that already exist.
		fmt.Sprintf(`INSERT INTO "%s" ("id") SELECT "id" FROM "%s" ORDER BY "rowid"`, s.idsTable(), s.table),
	)
	for _, fts := range s.ftsTables() {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO "%s" ("%s") VALUES ('rebuild')`, fts, fts))
	}
	return stmts
}

func aliased(cols []searchColumn, row string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = strings.ReplaceAll(c.expr, "{r}", row) + ` AS "` + c.name + `"`
	}
	return strings.Join(out, ", ")
}

func (s searchIndex) downSQL() []string {
	return []string{
		fmt.Sprintf(`DROP TRIGGER IF EXISTS "%s_ai"`, s.fts()),
		fmt.Sprintf(`DROP TRIGGER IF EXISTS "%s_ad"`, s.fts()),
		fmt.Sprintf(`DROP TRIGGER IF EXISTS "%s_au"`, s.fts()),
		fmt.Sprintf(`DROP TABLE IF EXISTS "%s"`, s.trgm()),
		fmt.Sprintf(`DROP TABLE IF EXISTS "%s"`, s.fts()),
		fmt.Sprintf(`DROP VIEW IF EXISTS "%s"`, s.view()),
		fmt.Sprintf(`DROP TABLE IF EXISTS "%s"`, s.idsTable()),
	}
}

func execAll(app core.App, stmts []string) error {
	for _, sql := range stmts {
		if _, err := app.DB().NewQuery(sql).Execute(); err != nil {
			return fmt.Errorf("%w\n%s", err, sql)
		}
	}
	return nil
}

func init() {
	m.Register(func(app core.App) error {
		return app.RunInTransaction(func(txApp core.App) error {
			for _, s := range searchIndexes {
				if err := execAll(txApp, s.upSQL()); err != nil {
					return err
				}
			}
			return nil
		})
	}, func(app core.App) error {
		return app.RunInTransaction(func(txApp core.App) error {
			for _, s := range searchIndexes {
				if err := execAll(txApp, s.downSQL()); err != nil {
					return err
				}
			}
			return nil
		})
	})
}
