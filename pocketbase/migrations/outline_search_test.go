package migrations_test

import (
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
)

// expectRows runs a query that returns one column and compares its values.
func expectRows(t *testing.T, app core.App, sql string, params dbx.Params, want ...string) {
	t.Helper()
	var got []string
	if err := app.DB().NewQuery(sql).Bind(params).Column(&got); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v\n%s %v", got, want, sql, params)
	}
}

// expectTitles checks the titles of documents matching an FTS5 query, best
// match first, ranked like Outline's ts_rank weights (A=1, C=0.2, D=0.1).
func expectTitles(t *testing.T, app core.App, query string, want ...string) {
	t.Helper()
	expectRows(t, app, `
		SELECT d.title FROM _documents_fts f
		JOIN _documents_search_ids m ON m.rid = f.rowid
		JOIN documents d ON d.id = m.id
		WHERE _documents_fts MATCH {:q}
		ORDER BY bm25(_documents_fts, 10.0, 2.0, 1.0), d.title`,
		dbx.Params{"q": query}, want...)
}

// checkIntegrity asks FTS5 to compare each index with its content view.
func checkIntegrity(t *testing.T, app core.App) {
	t.Helper()
	for _, fts := range []string{"_documents_fts", "_documents_title_trgm", "_collections_fts"} {
		_, err := app.DB().NewQuery(
			`INSERT INTO "` + fts + `" ("` + fts + `", rank) VALUES ('integrity-check', 1)`).Execute()
		if err != nil {
			t.Fatalf("%s integrity check: %v", fts, err)
		}
	}
}

type fixture struct {
	team, user, coll *core.Record
}

func seed(t *testing.T, app core.App, collection map[string]any) fixture {
	t.Helper()
	var f fixture
	f.team = save(t, app, "teams", map[string]any{"name": "Acme"})
	f.user = save(t, app, "users", map[string]any{
		"name": "Ada", "email": "ada@example.com", "teamId": f.team.Id,
	})
	collection["teamId"] = f.team.Id
	collection["createdById"] = f.user.Id
	f.coll = save(t, app, "collections", collection)
	return f
}

func (f fixture) newDoc(t *testing.T, app core.App, title, text string, previousTitles ...string) *core.Record {
	t.Helper()
	data := map[string]any{
		// Outline generates urlId in a model hook; it is unique.
		"urlId": security.RandomString(10),
		"title": title, "text": text, "teamId": f.team.Id,
		"outlineCollectionId": f.coll.Id,
		"createdById":         f.user.Id, "lastModifiedById": f.user.Id,
	}
	if previousTitles != nil {
		data["previousTitles"] = previousTitles
	}
	return save(t, app, "documents", data)
}

func TestOutlineSearch(t *testing.T) {
	app := newApp(t)

	f := seed(t, app, map[string]any{
		"name": "Engineering handbook", "description": "How we ship software",
	})

	deploy := f.newDoc(t, app, "Deploying", "We deploy every afternoon after the tests pass.")
	f.newDoc(t, app, "Onboarding", "New hires shadow a deploy in their first week.", "Welcome")
	f.newDoc(t, app, "Café menu", "")

	// Porter stemming, like Postgres's 'english' configuration; a title
	// match outranks a text match.
	expectTitles(t, app, "deploying", "Deploying", "Onboarding")
	expectTitles(t, app, "test", "Deploying")

	// Previous titles are searchable.
	expectTitles(t, app, "welcome", "Onboarding")

	// Accents are folded.
	expectTitles(t, app, "cafe", "Café menu")

	// Column filters work as with setweight-specific queries.
	expectTitles(t, app, "title:deploy", "Deploying")

	// Updating an indexed column reindexes the row.
	deploy.Set("title", "Releasing")
	deploy.Set("previousTitles", []string{"Deploying"})
	if err := app.Save(deploy); err != nil {
		t.Fatal(err)
	}
	expectTitles(t, app, "releasing", "Releasing")
	expectTitles(t, app, "title:deploy")
	expectTitles(t, app, "previousTitles:deploy", "Releasing")
	checkIntegrity(t, app)

	// Saving without changing an indexed column leaves the index alone.
	deploy.Set("popularityScore", 3)
	if err := app.Save(deploy); err != nil {
		t.Fatal(err)
	}
	expectTitles(t, app, "releasing", "Releasing")
	checkIntegrity(t, app)

	// The trigram index answers substring matches on titles.
	expectRows(t, app, `
		SELECT d.title FROM _documents_title_trgm f
		JOIN _documents_search_ids m ON m.rid = f.rowid
		JOIN documents d ON d.id = m.id
		WHERE f.title LIKE '%leas%'`, nil, "Releasing")

	// snippet() reads the text back through the content view.
	expectRows(t, app, `
		SELECT snippet(_documents_fts, 2, '[', ']', '…', 4) FROM _documents_fts
		WHERE _documents_fts MATCH 'afternoon'`, nil, "We deploy every [afternoon]…")

	// Collections are searched by name and description.
	expectRows(t, app, `
		SELECT c.name FROM _collections_fts f
		JOIN _collections_search_ids m ON m.rid = f.rowid
		JOIN collections c ON c.id = m.id
		WHERE _collections_fts MATCH 'shipping'`, nil, "Engineering handbook")

	// Schema changes made through PocketBase keep the triggers working,
	// including switching a field to multiple values, for which PocketBase
	// drops and recreates every view.
	docs, err := app.FindCollectionByNameOrId("documents")
	if err != nil {
		t.Fatal(err)
	}
	docs.Fields.Add(&core.TextField{Name: "notes"})
	if err := app.Save(docs); err != nil {
		t.Fatal(err)
	}
	for name, field := range map[string]string{
		"documents":   "parentDocumentId",
		"collections": "ownerId",
	} {
		c, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			t.Fatal(err)
		}
		relation, ok := c.Fields.GetByName(field).(*core.RelationField)
		if !ok {
			t.Fatalf("%s.%s is not a relation", name, field)
		}
		relation.MaxSelect = 2
		if err := app.Save(c); err != nil {
			t.Fatalf("%s.%s to multiple: %v", name, field, err)
		}
	}
	f.newDoc(t, app, "Incident review", "Postmortems are blameless.")
	expectTitles(t, app, "postmortem", "Incident review")

	// VACUUM may renumber PocketBase's own rowids, but not the search map's.
	if err := app.Vacuum(); err != nil {
		t.Fatal(err)
	}
	checkIntegrity(t, app)
	expectTitles(t, app, "postmortem", "Incident review")

	// Deletes, including the cascade from a team, leave the index.
	if err := app.Delete(deploy); err != nil {
		t.Fatal(err)
	}
	expectTitles(t, app, "releasing")
	if err := app.Delete(f.team); err != nil {
		t.Fatal(err)
	}
	expectTitles(t, app, "postmortem")
	checkIntegrity(t, app)
	expectRows(t, app, `SELECT id FROM _documents_search_ids`, nil)
}

func TestOutlineSearchIndexesExistingRecords(t *testing.T) {
	app := newApp(t)

	revertFrom(t, app, "1764612100_outline_search.go")

	// The down migration removes every search table, view and trigger.
	expectRows(t, app, `
		SELECT name FROM sqlite_master
		WHERE name GLOB '_*search*' OR name GLOB '_*fts*' OR name GLOB '_*trgm*'`, nil)

	f := seed(t, app, map[string]any{"name": "Engineering"})
	f.newDoc(t, app, "Existing", "Written before search existed.")

	if _, err := core.NewMigrationsRunner(app, core.AppMigrations).Up(); err != nil {
		t.Fatal(err)
	}
	expectTitles(t, app, "written", "Existing")
	checkIntegrity(t, app)
}

// revertFrom reverts the named migration and every app migration registered
// after it, and returns the reverted files.
func revertFrom(t *testing.T, app core.App, file string) []string {
	t.Helper()
	migrations := core.AppMigrations.Items()
	i := slices.IndexFunc(migrations, func(m *core.Migration) bool {
		return m.File == file
	})
	if i < 0 {
		t.Fatalf("%s is not registered", file)
	}
	reverted, err := core.NewMigrationsRunner(app, core.AppMigrations).Down(len(migrations) - i)
	if err != nil {
		t.Fatal(err)
	}
	return reverted
}
