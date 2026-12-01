package migrations_test

import (
	"reflect"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
)

// searchDocuments returns the titles of documents matching an FTS5 query,
// best match first, ranked like Outline's ts_rank weights (A=1, C=0.2, D=0.1).
func searchDocuments(t *testing.T, app core.App, query string) []string {
	t.Helper()
	var rows []struct {
		Title string `db:"title"`
	}
	err := app.DB().NewQuery(`
		SELECT d.title FROM _documents_fts f
		JOIN _documents_search_ids m ON m.rid = f.rowid
		JOIN documents d ON d.id = m.id
		WHERE _documents_fts MATCH {:q}
		ORDER BY bm25(_documents_fts, 10.0, 2.0, 1.0), d.title`).
		Bind(dbx.Params{"q": query}).All(&rows)
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	titles := []string{}
	for _, r := range rows {
		titles = append(titles, r.Title)
	}
	return titles
}

func expectTitles(t *testing.T, app core.App, query string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got := searchDocuments(t, app, query); !reflect.DeepEqual(got, want) {
		t.Fatalf("search %q: got %v, want %v", query, got, want)
	}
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

func TestOutlineSearch(t *testing.T) {
	app := newApp(t)

	team := save(t, app, "teams", map[string]any{"name": "Acme"})
	user := save(t, app, "users", map[string]any{
		"name": "Ada", "email": "ada@example.com", "teamId": team.Id,
	})
	coll := save(t, app, "collections", map[string]any{
		"name": "Engineering handbook", "description": "How we ship software",
		"teamId": team.Id, "createdById": user.Id,
	})
	newDoc := func(title, text string, previousTitles []string) *core.Record {
		data := map[string]any{
			// Outline generates urlId in a model hook; it is unique.
			"urlId": security.RandomString(10),
			"title": title, "text": text, "teamId": team.Id,
			"outlineCollectionId": coll.Id,
			"createdById":         user.Id, "lastModifiedById": user.Id,
		}
		if previousTitles != nil {
			data["previousTitles"] = previousTitles
		}
		return save(t, app, "documents", data)
	}

	deploy := newDoc("Deploying", "We deploy every afternoon after the tests pass.", nil)
	newDoc("Onboarding", "New hires shadow a deploy in their first week.", []string{"Welcome"})
	newDoc("Café menu", "", nil)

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

	// The trigram index answers substring matches on titles.
	var trgm []string
	if err := app.DB().NewQuery(`
		SELECT d.title FROM _documents_title_trgm f
		JOIN _documents_search_ids m ON m.rid = f.rowid
		JOIN documents d ON d.id = m.id
		WHERE f.title LIKE '%leas%'`).Column(&trgm); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(trgm, []string{"Releasing"}) {
		t.Fatalf("trigram: got %v", trgm)
	}

	// snippet() reads the text back through the content view.
	var snippet string
	if err := app.DB().NewQuery(`
		SELECT snippet(_documents_fts, 2, '[', ']', '…', 4) FROM _documents_fts
		WHERE _documents_fts MATCH 'afternoon'`).Row(&snippet); err != nil {
		t.Fatal(err)
	}
	if snippet != "We deploy every [afternoon]…" {
		t.Fatalf("snippet: got %q", snippet)
	}

	// Collections are searched by name and description.
	var collNames []string
	if err := app.DB().NewQuery(`
		SELECT c.name FROM _collections_fts f
		JOIN _collections_search_ids m ON m.rid = f.rowid
		JOIN collections c ON c.id = m.id
		WHERE _collections_fts MATCH 'shipping'`).Column(&collNames); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(collNames, []string{"Engineering handbook"}) {
		t.Fatalf("collections: got %v", collNames)
	}

	// A schema change made through PocketBase keeps the triggers working.
	docs, err := app.FindCollectionByNameOrId("documents")
	if err != nil {
		t.Fatal(err)
	}
	docs.Fields.Add(&core.TextField{Name: "summary"})
	if err := app.Save(docs); err != nil {
		t.Fatal(err)
	}
	newDoc("Incident review", "Postmortems are blameless.", nil)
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
	if err := app.Delete(team); err != nil {
		t.Fatal(err)
	}
	expectTitles(t, app, "postmortem")
	checkIntegrity(t, app)
	var left int
	if err := app.DB().NewQuery(`SELECT count(*) FROM _documents_search_ids`).Row(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("expected an empty search map, got %d rows", left)
	}
}

func TestOutlineSearchIndexesExistingRecords(t *testing.T) {
	app := newApp(t)

	runner := core.NewMigrationsRunner(app, core.AppMigrations)
	if _, err := runner.Down(1); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := app.DB().NewQuery(
		`SELECT count(*) FROM sqlite_master WHERE name LIKE '\_%search%' ESCAPE '\' OR name LIKE '\_%fts%' ESCAPE '\' OR name LIKE '\_%trgm%' ESCAPE '\'`).
		Row(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("expected the down migration to remove the search objects, %d left", tables)
	}

	team := save(t, app, "teams", map[string]any{"name": "Acme"})
	user := save(t, app, "users", map[string]any{
		"name": "Ada", "email": "ada@example.com", "teamId": team.Id,
	})
	coll := save(t, app, "collections", map[string]any{
		"name": "Engineering", "teamId": team.Id, "createdById": user.Id,
	})
	save(t, app, "documents", map[string]any{
		"title": "Existing", "text": "Written before search existed.",
		"teamId": team.Id, "outlineCollectionId": coll.Id,
		"createdById": user.Id, "lastModifiedById": user.Id,
	})

	if _, err := runner.Up(); err != nil {
		t.Fatal(err)
	}
	expectTitles(t, app, "written", "Existing")
	checkIntegrity(t, app)
}
