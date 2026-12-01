package pgimport

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// verify compares the imported records with the Postgres snapshot they were
// copied from and checks what the import built on top of them. Mismatches
// are added to r.Problems.
func verify(ctx context.Context, src pgx.Tx, app core.App, plans []tablePlan, opts Options, r *Report) error {
	db := app.DB()
	for _, t := range plans {
		count := TableCount{Table: t.name()}
		q := "SELECT COUNT(*) FROM " + pgx.Identifier{t.name()}.Sanitize()
		if err := src.QueryRow(ctx, q).Scan(&count.Source); err != nil {
			return err
		}
		var err error
		if count.Target, err = countRecords(db, t.name()); err != nil {
			return err
		}
		r.Tables = append(r.Tables, count)
		if count.Source != count.Target {
			r.problem("%s: %d rows in Postgres, %d records imported", t.name(), count.Source, count.Target)
		}

		if err := verifyColumns(ctx, src, db, t, r); err != nil {
			return err
		}
		for _, c := range t.columns {
			if c.DataType == "bytea" && t.hasID {
				if err := verifyBinary(ctx, src, db, t.name(), c.Name, r); err != nil {
					return err
				}
			}
		}
		if err := verifyRelations(db, t.collection, r); err != nil {
			return err
		}
	}
	if err := verifySearch(db, r); err != nil {
		return err
	}
	if err := verifyAccounts(app, r); err != nil {
		return err
	}
	if opts.FilesDir != "" {
		missing, err := missingFiles(app, opts.FilesPrefix)
		if err != nil {
			return err
		}
		r.MissingFiles = missing
	}
	return nil
}

func (r *Report) problem(format string, args ...any) {
	r.Problems = append(r.Problems, fmt.Sprintf(format, args...))
}

// verifyColumns checks, column by column, that as many rows hold a value in
// PocketBase as in Postgres. NULL, empty text, false and 0 count as no
// value, as PocketBase stores them alike. It catches a column that did not
// make it across, which the row counts alone would not.
func verifyColumns(ctx context.Context, src pgx.Tx, db dbx.Builder, t tablePlan, r *Report) error {
	if len(t.columns) == 0 {
		return nil
	}
	srcExprs := make([]string, len(t.columns))
	dstExprs := make([]string, len(t.columns))
	for i, c := range t.columns {
		col := pgx.Identifier{c.Name}.Sanitize()
		field := "[[" + t.fields[i].GetName() + "]]"
		switch c.DataType {
		case "boolean":
			srcExprs[i], dstExprs[i] = col, field
		case "smallint", "integer", "bigint", "double precision", "numeric", "real":
			srcExprs[i], dstExprs[i] = col+" <> 0", field+" != 0"
		case "bytea":
			srcExprs[i], dstExprs[i] = "octet_length("+col+") > 0", field+" != ''"
		case "json", "jsonb", "ARRAY":
			srcExprs[i], dstExprs[i] = col+" IS NOT NULL", field+" IS NOT NULL AND "+field+" NOT IN ('', 'null')"
			if c.DataType != "ARRAY" {
				srcExprs[i] += " AND " + col + "::text <> 'null'"
			}
		default:
			srcExprs[i], dstExprs[i] = col+"::text <> ''", field+" != ''"
		}
		srcExprs[i] = "COUNT(*) FILTER (WHERE " + srcExprs[i] + ")"
		dstExprs[i] = "COUNT(*) FILTER (WHERE " + dstExprs[i] + ")"
	}

	want := make([]int64, len(t.columns))
	scan := make([]any, len(want))
	for i := range want {
		scan[i] = &want[i]
	}
	q := fmt.Sprintf("SELECT %s FROM %s", strings.Join(srcExprs, ", "), pgx.Identifier{t.name()}.Sanitize())
	if err := src.QueryRow(ctx, q).Scan(scan...); err != nil {
		return err
	}

	got := dbx.NullStringMap{}
	q = fmt.Sprintf("SELECT %s FROM {{%s}}", aliased(dstExprs), t.name())
	if err := db.NewQuery(q).One(got); err != nil {
		return err
	}
	for i, c := range t.columns {
		if n := got[fmt.Sprintf("c%d", i)].String; n != fmt.Sprint(want[i]) {
			r.problem("%s.%s: %d values in Postgres, %s in PocketBase", t.name(), c.Name, want[i], n)
		}
	}
	return nil
}

func aliased(exprs []string) string {
	out := make([]string, len(exprs))
	for i, e := range exprs {
		out[i] = fmt.Sprintf("%s AS c%d", e, i)
	}
	return strings.Join(out, ", ")
}

// verifyBinary checks that each binary value, such as a document's Y.js
// state, decodes to the same bytes as in Postgres.
func verifyBinary(ctx context.Context, src pgx.Tx, db dbx.Builder, table, column string, r *Report) error {
	col := pgx.Identifier{column}.Sanitize()
	rows, err := src.Query(ctx, fmt.Sprintf(`SELECT id::text, sha256(%s) FROM %s WHERE octet_length(%s) > 0`,
		col, pgx.Identifier{table}.Sanitize(), col))
	if err != nil {
		return err
	}
	want := map[string][]byte{}
	var id string
	var sum []byte
	if _, err := pgx.ForEachRow(rows, []any{&id, &sum}, func() error {
		want[id] = sum
		return nil
	}); err != nil {
		return err
	}

	var got []struct {
		ID    string `db:"id"`
		Value string `db:"value"`
	}
	err = db.Select("id", fmt.Sprintf("[[%s]] AS value", column)).From(table).
		Where(dbx.NewExp(fmt.Sprintf("[[%s]] != ''", column))).All(&got)
	if err != nil {
		return err
	}
	bad := 0
	for _, g := range got {
		raw, err := base64.StdEncoding.DecodeString(g.Value)
		h := sha256.Sum256(raw)
		if err != nil || string(want[g.ID]) != string(h[:]) {
			bad++
		}
		delete(want, g.ID)
	}
	bad += len(want)
	if bad > 0 {
		r.problem("%s.%s: %d binary values differ from Postgres", table, column, bad)
	}
	return nil
}

// verifyRelations checks that every relation points at an existing record.
// Postgres's foreign keys guarantee it for the source, so a dangling one
// means records went missing.
func verifyRelations(db dbx.Builder, c *core.Collection, r *Report) error {
	for _, f := range c.Fields {
		rel, ok := f.(*core.RelationField)
		if !ok {
			continue
		}
		var target string
		if err := db.Select("name").From("_collections").Where(dbx.HashExp{"id": rel.CollectionId}).Row(&target); err != nil {
			return err
		}
		var n int64
		q := fmt.Sprintf("SELECT COUNT(*) FROM {{%s}} WHERE [[%s]] != '' AND [[%s]] NOT IN (SELECT id FROM {{%s}})",
			c.Name, rel.Name, rel.Name, target)
		if err := db.NewQuery(q).Row(&n); err != nil {
			return err
		}
		if n > 0 {
			r.problem("%s.%s: %d records point at a missing %s record", c.Name, rel.Name, n, target)
		}
	}
	return nil
}

// verifySearch checks each FTS5 index's integrity and that its id map
// covers every record of the indexed table.
func verifySearch(db dbx.Builder, r *Report) error {
	names, err := ftsTables(db)
	if err != nil {
		return err
	}
	for _, name := range names {
		q := fmt.Sprintf("INSERT INTO {{%s}} ([[%s]], rank) VALUES ('integrity-check', 1)", name, name)
		if _, err := db.NewQuery(q).Execute(); err != nil {
			r.problem("search index %s: %v", name, err)
		}
	}

	var maps []string
	if err := db.NewQuery(`SELECT name FROM sqlite_master
		WHERE type = 'table' AND name GLOB '_*_search_ids' ORDER BY name`).Column(&maps); err != nil {
		return err
	}
	for _, m := range maps {
		table := strings.TrimSuffix(strings.TrimPrefix(m, "_"), "_search_ids")
		indexed, err := countRecords(db, m)
		if err != nil {
			return err
		}
		total, err := countRecords(db, table)
		if err != nil {
			return err
		}
		if indexed != total {
			r.problem("search: %d of %d %s records are indexed", indexed, total, table)
		}
	}
	return nil
}

// verifyAccounts checks that every workspace user who can sign in has an
// account, and every provider identity of one is linked to it.
func verifyAccounts(app core.App, r *Report) error {
	accounts, err := app.FindCollectionByNameOrId(accountsCollection)
	if err != nil {
		return err
	}
	db := app.DB()

	var n int64
	err = db.NewQuery(`SELECT COUNT(*) FROM users u
		WHERE u.deletedAt = '' AND (u.email != '' OR u.id IN (SELECT userId FROM user_authentications))
		  AND u.accountId NOT IN (SELECT id FROM accounts)`).Row(&n)
	if err != nil {
		return err
	}
	if n > 0 {
		r.problem("accounts: %d users who can sign in have no account", n)
	}

	err = db.NewQuery(`SELECT COUNT(*) FROM user_authentications ua
		JOIN authentication_providers ap ON ap.id = ua.authenticationProviderId
		JOIN users u ON u.id = ua.userId AND u.deletedAt = ''
		WHERE NOT EXISTS (
		  SELECT 1 FROM _externalAuths e
		  WHERE e.collectionRef = {:accounts} AND e.provider = ap.name AND e.providerId = ua.providerId
		)`).Bind(dbx.Params{"accounts": accounts.Id}).Row(&n)
	if err != nil {
		return err
	}
	if n > 0 {
		r.problem("accounts: %d sign-ins of users are not linked to an account", n)
	}
	return nil
}
