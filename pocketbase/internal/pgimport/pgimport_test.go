package pgimport

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/schema"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func TestPlanAccounts(t *testing.T) {
	users := []workspaceUser{
		{ID: "u1", TeamID: "A", Email: "Ada@Example.com", Name: "Ada"},
		{ID: "u2", TeamID: "B", Email: "ada@example.com", Name: "Ada B"},
		{ID: "u3", TeamID: "A", Email: "bob@example.com", Name: "Bob"},
		{ID: "u4", TeamID: "A", Email: "ADA@example.com", Name: "Ada again"},
		{ID: "u5", TeamID: "C", Email: "", Name: "No email"},
		{ID: "u6", TeamID: "C", Email: "", Name: "Nothing"},
		{ID: "u7", TeamID: "C", Email: "carol@example.com", Name: "Carol"},
	}
	identities := []identity{
		{UserID: "u1", Provider: "google", Subject: "g1"},
		{UserID: "u5", Provider: "oidc", Subject: "o5"},

		// Same Google identity as Ada: Carol is Ada under another email.
		{UserID: "u7", Provider: "google", Subject: "g1"},
		{UserID: "gone", Provider: "google", Subject: "g9"},
	}
	plans, warnings := planAccounts(users, identities)

	type got struct {
		Email      string
		Users      string
		Identities int
	}
	var have []got
	for _, p := range plans {
		have = append(have, got{p.Email, strings.Join(p.Users, ","), len(p.Identities)})
	}
	want := []got{
		{"Ada@Example.com", "u1,u2,u7", 1},
		{"bob@example.com", "u3", 0},
		{"", "u4", 0},
		{"", "u5", 1},
	}
	if !slices.Equal(have, want) {
		t.Fatalf("accounts:\n got %v\nwant %v", have, want)
	}
	if plans[0].Name != "Ada" {
		t.Errorf("account name = %q, want the most recent user's", plans[0].Name)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "u4") {
		t.Errorf("warnings = %q", warnings)
	}
}

// An account links one identity per provider, as _externalAuths has a
// unique index on account and provider.
func TestPlanAccountsOneIdentityPerProvider(t *testing.T) {
	users := []workspaceUser{
		{ID: "u1", TeamID: "A", Email: "eve@example.com"},
		{ID: "u2", TeamID: "B", Email: "eve@example.com"},
		{ID: "u3", TeamID: "C", Email: "joe@example.com"},
	}
	identities := []identity{
		// Eve's Slack users in two Slack workspaces.
		{UserID: "u1", Provider: "slack", Subject: "S-A"},
		{UserID: "u2", Provider: "slack", Subject: "S-B"},

		// Joe signed in with two Google accounts.
		{UserID: "u3", Provider: "google", Subject: "g1"},
		{UserID: "u3", Provider: "google", Subject: "g2"},
	}
	plans, warnings := planAccounts(users, identities)

	var have []string
	for _, p := range plans {
		var ids []string
		for _, id := range p.Identities {
			ids = append(ids, id.Provider+":"+id.Subject)
		}
		have = append(have, fmt.Sprintf("%s %s [%s]", p.Email, strings.Join(p.Users, ","), strings.Join(ids, ",")))
	}
	want := []string{
		"eve@example.com u1 [slack:S-A]",
		" u2 [slack:S-B]",
		"joe@example.com u3 [google:g1]",
	}
	if !slices.Equal(have, want) {
		t.Fatalf("accounts:\n got %q\nwant %q", have, want)
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "u2") || !strings.Contains(warnings[1], "g2") {
		t.Errorf("warnings = %q", warnings)
	}
}

// TestImport copies a Postgres database migrated with Outline's migrations
// and seeded with rows in every table. Set PGIMPORT_TEST_DSN to such a
// database (migrated, may be empty); the test works on a copy of it, so the
// role needs CREATEDB.
func TestImport(t *testing.T) {
	dsn := os.Getenv("PGIMPORT_TEST_DSN")
	if dsn == "" {
		t.Skip("set PGIMPORT_TEST_DSN to a Postgres database migrated with Outline's migrations")
	}
	ctx := context.Background()
	dsn = copyDatabase(t, ctx, dsn)

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	ids := seed(t, ctx, conn)

	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	filesDir := t.TempDir()
	writeFile(t, filepath.Join(filesDir, "uploads", "u1", "a1", "hello.txt"), "hello")
	writeFile(t, filepath.Join(filesDir, "avatars", "u1", "me.png"), "png")

	var log bytes.Buffer
	r, err := Run(ctx, app, Options{DSN: dsn, FilesDir: filesDir, FilesPrefix: "outline", Log: &log})
	if err != nil {
		t.Fatalf("import: %v\n%s", err, log.String())
	}
	var report bytes.Buffer
	r.Print(&report)
	t.Log(report.String())

	if len(r.Problems) > 0 {
		t.Fatalf("verification problems: %q", r.Problems)
	}
	if len(r.Tables) != 41 {
		t.Errorf("imported %d tables, want 41", len(r.Tables))
	}
	for _, c := range r.Tables {
		if c.Source == 0 || c.Source != c.Target {
			t.Errorf("%s: %d rows, %d records", c.Table, c.Source, c.Target)
		}
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], ids.users[3]) {
		t.Errorf("warnings = %q, want one about user %s", r.Warnings, ids.users[3])
	}

	t.Run("values", func(t *testing.T) {
		doc, err := app.FindRecordById("documents", ids.document)
		if err != nil {
			t.Fatal(err)
		}
		state, err := base64.StdEncoding.DecodeString(doc.GetString("state"))
		if err != nil || !bytes.Equal(state, ids.state) {
			t.Errorf("state = %v, %v; want %v", state, err, ids.state)
		}
		if got := doc.GetDateTime("createdAt").Time(); !got.Equal(seedTime.Truncate(time.Millisecond)) {
			t.Errorf("createdAt = %v, want %v", got, seedTime)
		}
		if doc.GetString("outlineCollectionId") == "" {
			t.Error("collectionId was not copied to outlineCollectionId")
		}
		if got := doc.GetStringSlice("previousTitles"); !slices.Equal(got, []string{"a", "b"}) {
			t.Errorf("previousTitles = %q", got)
		}
		if got := doc.GetStringSlice("ownerIds"); len(got) != 2 || len(got[0]) != 36 {
			t.Errorf("ownerIds = %q", got)
		}
		var content map[string]any
		if err := doc.UnmarshalJSONField("content", &content); err != nil || content["seed"] != float64(0) {
			t.Errorf("content = %v, %v", content, err)
		}
		if doc.GetFloat("popularityScore") != 0 || !doc.GetBool("isWelcome") {
			t.Errorf("popularityScore = %v, isWelcome = %v", doc.GetFloat("popularityScore"), doc.GetBool("isWelcome"))
		}
		if doc.GetString("deletedAt") != "" {
			t.Errorf("deletedAt = %q, want empty for NULL", doc.GetString("deletedAt"))
		}
		user, err := app.FindRecordById("users", ids.users[0])
		if err != nil {
			t.Fatal(err)
		}
		if user.GetString("role") != "admin" {
			t.Errorf("role = %q", user.GetString("role"))
		}
		if updated := user.GetDateTime("updatedAt").Time(); !updated.Equal(seedTime.Truncate(time.Millisecond)) {
			t.Errorf("updatedAt = %v, want it kept", updated)
		}
		passkey, err := app.FindRecordById("user_passkeys", ids.passkey)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := passkey.GetString("credentialPublicKey"), base64.RawURLEncoding.EncodeToString(passkeyKey); got != want {
			t.Errorf("credentialPublicKey = %q, want base64url %q", got, want)
		}
		var groupUsers int64
		if err := app.DB().NewQuery("SELECT COUNT(*) FROM group_users WHERE length(id) = 36").Row(&groupUsers); err != nil || groupUsers == 0 {
			t.Errorf("group_users ids: %d, %v", groupUsers, err)
		}
	})

	t.Run("accounts", func(t *testing.T) {
		if r.Accounts != 4 || r.ExternalAuths != 3 || r.LinkedUsers != 5 {
			t.Fatalf("accounts %d, identities %d, users %d; want 4, 3, 5", r.Accounts, r.ExternalAuths, r.LinkedUsers)
		}
		accountOf := func(i int) string {
			u, err := app.FindRecordById("users", ids.users[i])
			if err != nil {
				t.Fatal(err)
			}
			return u.GetString("accountId")
		}
		ada := accountOf(0)
		if ada == "" || accountOf(1) != ada {
			t.Errorf("Ada's users in two workspaces should share an account: %q, %q", ada, accountOf(1))
		}
		if accountOf(3) == "" || accountOf(3) == ada {
			t.Errorf("Ada's second user in the same workspace needs its own account, got %q", accountOf(3))
		}
		if accountOf(4) != "" {
			t.Error("a deleted user got an account")
		}
		account, err := app.FindRecordById(auth.AccountsCollection, ada)
		if err != nil {
			t.Fatal(err)
		}
		if account.Email() != "Ada@Example.com" || !account.Verified() || account.GetString("name") != "Ada" {
			t.Errorf("account = %q %v %q", account.Email(), account.Verified(), account.GetString("name"))
		}
		external, err := app.FindFirstExternalAuthByExpr(dbx.HashExp{"provider": "google", "providerId": "g-1"})
		if err != nil || external.RecordRef() != ada {
			t.Errorf("google g-1 identity: %v, %v", external, err)
		}

		// Ada signs in to the first workspace as before the import.
		res, err := auth.Provision(app, auth.Config{}, nil, ids.teams[0], auth.Profile{
			Provider: "google", ProviderDisplayName: "Google", ProviderID: "example.com",
			Subject: "g-1", Email: "Ada@Example.com", EmailVerified: true, Name: "Ada",
		}, "127.0.0.1")
		if err != nil {
			t.Fatalf("sign-in after import: %v", err)
		}
		if res.User.Id != ids.users[0] || res.Account.Id != ada {
			t.Errorf("sign-in matched user %s, account %s; want %s, %s", res.User.Id, res.Account.Id, ids.users[0], ada)
		}
	})

	t.Run("search", func(t *testing.T) {
		var found []string
		err := app.DB().NewQuery(`SELECT d.id FROM _documents_fts f
			JOIN _documents_search_ids m ON m.rid = f.rowid
			JOIN documents d ON d.id = m.id
			WHERE _documents_fts MATCH 'migrating'`).Column(&found)
		if err != nil || !slices.Equal(found, []string{ids.document}) {
			t.Errorf("search found %v, %v; want %s", found, err, ids.document)
		}
	})

	t.Run("files", func(t *testing.T) {
		if r.FilesCopied != 2 {
			t.Errorf("copied %d files, want 2", r.FilesCopied)
		}
		data, err := files.NewStorage(app, "outline").Read("uploads/u1/a1/hello.txt")
		if err != nil || string(data) != "hello" {
			t.Errorf("file = %q, %v", data, err)
		}
		if len(r.MissingFiles) != 2 || !slices.Contains(r.MissingFiles, "uploads/u1/a2/missing.png") {
			t.Errorf("missing files = %q", r.MissingFiles)
		}
	})

	t.Run("refuses a second import", func(t *testing.T) {
		_, err := Run(ctx, app, Options{DSN: dsn})
		if err == nil || !strings.Contains(err.Error(), "empty database") {
			t.Errorf("err = %v", err)
		}
	})
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyDatabase creates a copy of the database at dsn, dropped when the test
// ends, and returns its connection string.
func copyDatabase(t *testing.T, ctx context.Context, dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	template := strings.TrimPrefix(u.Path, "/")
	name := fmt.Sprintf("pgimport_test_%d", time.Now().UnixNano())
	u.Path = "/postgres"
	admin, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close(ctx)
	})
	if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s", name, pgx.Identifier{template}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

var seedTime = time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)

// passkeyKey is a public key whose base64 and base64url encodings differ.
var passkeyKey = []byte{0xfb, 0xff, 0xbf, 1}

type seeded struct {
	passkey  string
	teams    []string
	users    []string
	document string
	state    []byte
}

// seed fills every table with rows. A few rows are set up for the accounts,
// search and files checks; every other value is generated from the column
// type, so each column type and table goes through the import.
func seed(t *testing.T, ctx context.Context, conn *pgx.Conn) seeded {
	teams := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	users := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	providers := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	ids := seeded{passkey: uuid.NewString(), teams: teams, users: users, document: uuid.NewString(), state: []byte{0, 1, 2, 255, 'y', 'j', 's'}}
	ago := func(h int) time.Time { return seedTime.Add(-time.Duration(h) * time.Hour) }

	overrides := map[string][]map[string]any{
		"teams": {
			{"id": teams[0], "deletedAt": nil, "suspendedAt": nil},
			{"id": teams[1]}, {"id": teams[2]},
		},
		"users": {
			{"id": users[0], "teamId": teams[0], "email": "Ada@Example.com", "name": "Ada", "role": "admin", "lastActiveAt": ago(1), "deletedAt": nil, "suspendedAt": nil},
			{"id": users[1], "teamId": teams[1], "email": "ada@example.com", "lastActiveAt": ago(2), "deletedAt": nil},
			{"id": users[2], "teamId": teams[0], "email": "bob@example.com", "lastActiveAt": ago(3), "deletedAt": nil},
			{"id": users[3], "teamId": teams[0], "email": "ADA@example.com", "lastActiveAt": ago(4), "deletedAt": nil},
			{"id": users[4], "teamId": teams[0], "email": "zed@example.com", "lastActiveAt": ago(5), "deletedAt": ago(5)},
			{"id": users[5], "teamId": teams[1], "email": nil, "lastActiveAt": ago(6), "deletedAt": nil},
		},
		"authentication_providers": {
			{"id": providers[0], "teamId": teams[0], "name": "google", "providerId": "example.com", "enabled": true},
			{"id": providers[1], "teamId": teams[1], "name": "google"},
			{"id": providers[2], "teamId": teams[0], "name": "oidc"},
		},
		"user_authentications": {
			{"userId": users[0], "authenticationProviderId": providers[0], "providerId": "g-1"},
			{"userId": users[1], "authenticationProviderId": providers[1], "providerId": "g-1"},
			{"userId": users[2], "authenticationProviderId": providers[2], "providerId": "o-3"},
			{"userId": users[5], "authenticationProviderId": providers[1], "providerId": "g-6"},
			{"userId": users[4], "authenticationProviderId": providers[0], "providerId": "g-5"},
		},
		"documents": {{
			"id": ids.document, "teamId": teams[0], "title": "Migration notes",
			"text": "We are migrating Outline to PocketBase.", "state": ids.state,
			"previousTitles": []string{"a", "b"}, "deletedAt": nil, "popularityScore": 0.0, "isWelcome": true,
		}},
		"attachments": {
			{"key": "uploads/u1/a1/hello.txt", "contentType": "text/plain"},
			{"key": "uploads/u1/a2/missing.png"},
		},

		// collections_owner_permission_check: a collection with an owner has
		// no permission.
		"collections": {{"permission": nil}, {"permission": nil}, {"permission": nil}},

		// oauth_clients_check: a client of a workspace has no https client id.
		"oauth_clients": {{"clientId": "client-0"}, {"clientId": "client-1"}, {"clientId": "client-2"}},
		"user_passkeys": {{"id": ids.passkey, "credentialPublicKey": passkeyKey}},
	}
	seedTables(t, ctx, conn, overrides)
	return ids
}

type seedColumn struct {
	Table    string
	Name     string
	DataType string
	UdtName  string
	Nullable bool
	MaxLen   *int32
	FKTable  *string
}

// seedTables inserts three rows (or as many as overrides has) into every
// table, in foreign key order. Generated values reference rows of earlier
// tables; a foreign key to a table not filled yet is left NULL.
func seedTables(t *testing.T, ctx context.Context, conn *pgx.Conn, overrides map[string][]map[string]any) {
	t.Helper()
	rows, err := conn.Query(ctx, `
		SELECT c.table_name, c.column_name, c.data_type, c.udt_name, c.is_nullable = 'YES',
		       c.character_maximum_length, fk.dst
		FROM information_schema.columns c
		JOIN information_schema.tables t
		  ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		LEFT JOIN (
		  SELECT src.relname AS src, a.attname AS col, dst.relname AS dst
		  FROM pg_constraint con
		  JOIN pg_class src ON src.oid = con.conrelid
		  JOIN pg_class dst ON dst.oid = con.confrelid
		  JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = con.conkey[1]
		  WHERE con.contype = 'f' AND cardinality(con.conkey) = 1
		) fk ON fk.src = c.table_name AND fk.col = c.column_name
		WHERE c.table_schema = 'public' AND c.table_name <> 'SequelizeMeta'
		  AND t.table_type = 'BASE TABLE'
		ORDER BY c.table_name, c.ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[seedColumn])
	if err != nil {
		t.Fatal(err)
	}
	enums := map[string][]string{}
	rows, err = conn.Query(ctx, `SELECT t.typname, e.enumlabel FROM pg_type t
		JOIN pg_enum e ON e.enumtypid = t.oid ORDER BY t.typname, e.enumsortorder`)
	if err != nil {
		t.Fatal(err)
	}
	var typ, label string
	if _, err := pgx.ForEachRow(rows, []any{&typ, &label}, func() error {
		enums[typ] = append(enums[typ], label)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	byTable := map[string][]seedColumn{}
	var tables []string
	for _, c := range columns {
		if byTable[c.Table] == nil {
			tables = append(tables, c.Table)
		}
		byTable[c.Table] = append(byTable[c.Table], c)
	}

	// Tables go after those their foreign keys point at. Where keys form a
	// cycle, optional keys give way and are left NULL.
	var order []string
	done := map[string]bool{}
	ready := func(table string, requiredOnly bool) bool {
		for _, c := range byTable[table] {
			if c.FKTable != nil && *c.FKTable != table && !done[*c.FKTable] && (!requiredOnly || !c.Nullable) {
				return false
			}
		}
		return true
	}
	for len(order) < len(tables) {
		next := slices.IndexFunc(tables, func(table string) bool { return !done[table] && ready(table, false) })
		if next < 0 {
			next = slices.IndexFunc(tables, func(table string) bool { return !done[table] && ready(table, true) })
		}
		if next < 0 {
			t.Fatal("foreign keys form a required cycle")
		}
		order = append(order, tables[next])
		done[tables[next]] = true
	}

	inserted := map[string][]string{}
	for _, table := range order {
		n := max(3, len(overrides[table]))
		for i := range n {
			var names, params []string
			var args []any
			var id string
			for _, c := range byTable[table] {
				v, ok := any(nil), false
				if i < len(overrides[table]) {
					v, ok = overrides[table][i][c.Name]
				}
				if !ok {
					if v, ok = seedValue(c, i, enums, inserted, table); !ok {
						continue
					}
				}
				if c.Name == "id" {
					id = v.(string)
				}
				names = append(names, pgx.Identifier{c.Name}.Sanitize())
				args = append(args, v)
				params = append(params, fmt.Sprintf("$%d", len(args)))
			}
			q := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", pgx.Identifier{table}.Sanitize(),
				strings.Join(names, ", "), strings.Join(params, ", "))
			if _, err := conn.Exec(ctx, q, args...); err != nil {
				t.Fatalf("seed %s row %d: %v", table, i, err)
			}
			if id != "" {
				inserted[table] = append(inserted[table], id)
			}
		}
	}
}

// seedValue generates row i's value for a column. It returns false to leave
// the column to its default.
func seedValue(c seedColumn, i int, enums map[string][]string, inserted map[string][]string, table string) (any, bool) {
	if c.FKTable != nil {
		targets := inserted[*c.FKTable]
		if *c.FKTable == table || len(targets) == 0 {
			return nil, true
		}
		return targets[i%len(targets)], true
	}
	switch c.DataType {
	case "uuid":
		return uuid.NewString(), true
	case "character varying", "text":
		s := fmt.Sprintf("%s-%s-%d", table, c.Name, i)
		if c.MaxLen != nil && len(s) > int(*c.MaxLen) {
			s = s[len(s)-int(*c.MaxLen):]
		}
		return s, true
	case "USER-DEFINED":
		values := enums[c.UdtName]
		return values[i%len(values)], true
	case "boolean":
		return i%2 == 0, true
	case "smallint", "integer", "bigint":
		return i + 1, true
	case "double precision", "numeric", "real":
		return 1.5 * float64(i), true
	case "json", "jsonb":
		return map[string]any{"seed": i, "nested": map[string]any{"list": []any{1, "x", nil}}}, true
	case "ARRAY":
		if c.UdtName == "_uuid" {
			return []string{uuid.NewString(), uuid.NewString()}, true
		}
		return []string{"x", fmt.Sprint(i)}, true
	case "bytea":
		return []byte{byte(i), 0, 'b', 'i', 'n'}, true
	case "timestamp with time zone", "timestamp without time zone":
		return seedTime.Add(-time.Duration(i) * time.Minute), true
	case "date":
		return time.Date(2026, 1, 2+i, 0, 0, 0, 0, time.UTC), true
	}
	return nil, false
}

func TestPlanTablesRefusesMissingColumns(t *testing.T) {
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	// stars as an older Outline's Postgres might have it, without most of
	// today's columns.
	tables := map[string][]sourceColumn{"stars": {{Name: "id", DataType: "uuid"}, {Name: "userId", DataType: "uuid"}}}

	r := &Report{}
	_, err = planTables(app, tables, false, r)
	if err == nil || !strings.Contains(err.Error(), "--allow-missing-columns") {
		t.Fatalf("without the flag: err = %v, want a refusal naming --allow-missing-columns", err)
	}

	// Postgres's names: collectionId, not the field it lands in.
	for _, want := range []string{"column stars.documentId", "column stars.collectionId", "table emojis"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("without the flag: err = %v, want it to name %s", err, want)
		}
	}

	r = &Report{}
	plans, err := planTables(app, tables, true, r)
	if err != nil {
		t.Fatalf("with the flag: %v", err)
	}
	for _, want := range []string{"column stars.documentId ", "table emojis "} {
		if !slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.HasPrefix(w, want) }) {
			t.Errorf("with the flag: warnings %q, want one for %s", r.Warnings, want)
		}
	}
	if len(plans) != 1 {
		t.Errorf("with the flag: %d plans, want one", len(plans))
	}
}

// A Postgres from an older Outline that only lacks a table the collections
// have is refused too.
func TestPlanTablesRefusesMissingTables(t *testing.T) {
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	// Every table with every column, as a migrated Postgres has them,
	// except emojis.
	collections, err := app.FindAllCollections(core.CollectionTypeBase)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string][]sourceColumn{}
	for _, c := range collections {
		if c.System || c.Name == "emojis" {
			continue
		}
		for _, f := range c.Fields {
			if c.Name+"."+f.GetName() == "users.accountId" {
				continue
			}
			tables[c.Name] = append(tables[c.Name], sourceColumn{Name: schema.ColumnName(f.GetName()), DataType: "text"})
		}
	}

	r := &Report{}
	_, err = planTables(app, tables, false, r)
	if err == nil || !strings.Contains(err.Error(), "table emojis") || strings.Contains(err.Error(), "column ") {
		t.Fatalf("without the flag: err = %v, want a refusal naming only table emojis", err)
	}

	r = &Report{}
	if _, err := planTables(app, tables, true, r); err != nil {
		t.Fatalf("with the flag: %v", err)
	}
	if len(r.Warnings) != 1 || !strings.HasPrefix(r.Warnings[0], "table emojis ") {
		t.Errorf("with the flag: warnings %q, want one for table emojis", r.Warnings)
	}
}

// With --allow-missing-columns, a field without a column gets its Outline
// column's default, as the migration that added the column would have
// written, rather than PocketBase's zero value.
func TestPlanTablesDefaultsMissingColumns(t *testing.T) {
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	// shares without allowIndexing (default true) or documentId (no default).
	tables := map[string][]sourceColumn{"shares": {{Name: "id", DataType: "uuid"}, {Name: "published", DataType: "boolean"}}}
	r := &Report{}
	plans, err := planTables(app, tables, true, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 1 {
		t.Fatalf("%d plans, want one", len(plans))
	}
	if got, ok := plans[0].defaults["allowIndexing"]; !ok || got != true {
		t.Errorf("allowIndexing default = %v, %v; want true", got, ok)
	}
	if _, ok := plans[0].defaults["published"]; ok {
		t.Error("published has a column, so it must keep Postgres's values, NULL included")
	}
	if _, ok := plans[0].defaults["documentId"]; ok {
		t.Error("documentId has no default")
	}
	if !slices.Contains(r.Warnings, "column shares.allowIndexing is not in Postgres; its values are Outline's default, true") {
		t.Errorf("warnings %q, want one giving allowIndexing's default", r.Warnings)
	}
}
