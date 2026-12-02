package searches_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/searches"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app     core.App
	handler http.Handler
	user    *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	searches.Register(app, service.Deps{}.WithDefaults(app))
	f := &fixture{app: app, handler: testutil.Handler(t, app)}
	f.user = testutil.User(t, app, testutil.Team(t, app, "Acme"), "user@acme.test", "member")
	return f
}

// search is buildSearchQuery: a search by user from the app.
func (f *fixture) search(t *testing.T, user *core.Record, query, source string) *core.Record {
	return testutil.Save(t, f.app, "search_queries", map[string]any{
		"userId": user.Id, "teamId": user.GetString("teamId"), "query": query, "source": source,
	})
}

func (f *fixture) remaining(t *testing.T) int {
	t.Helper()
	n, err := f.app.CountRecords("search_queries", dbx.HashExp{"userId": f.user.Id, "teamId": f.user.GetString("teamId")})
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func TestSearchesList(t *testing.T) {
	f := setup(t)
	f.search(t, f.user, "query", "app")
	f.search(t, f.user, "foo", "app")
	f.search(t, f.user, "bar", "api")
	other := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "other@other.test", "member")
	f.search(t, other, "secret", "app")
	user := testutil.NewClient(t, f.app, f.handler, f.user)

	// should succeed with status 200 ok returning results
	data := user.Post("/api/searches.list", nil).Expect(t, http.StatusOK).List()
	var queries []string
	for _, s := range data {
		queries = append(queries, s["query"].(string))
	}
	slices.Sort(queries)
	if !slices.Equal(queries, []string{"bar", "foo", "query"}) {
		t.Fatalf("unexpected searches %v", queries)
	}
	if data[0]["score"] != nil || data[0]["answer"] != nil || data[0]["createdAt"] == nil {
		t.Fatalf("unexpected search %v", data[0])
	}

	// should allow filtering by source
	if data := user.Post("/api/searches.list", map[string]any{"source": "api"}).Expect(t, http.StatusOK).List(); len(data) != 1 || data[0]["query"] != "bar" {
		t.Fatalf("unexpected filtered searches %v", data)
	}
}

func TestSearchesUpdate(t *testing.T) {
	f := setup(t)
	search := f.search(t, f.user, "query", "app")
	user := testutil.NewClient(t, f.app, f.handler, f.user)

	// should fail with status 400 bad request when an invalid id is provided
	user.Post("/api/searches.update", map[string]any{"id": "id", "score": 1}).Expect(t, http.StatusBadRequest)
	// should fail with status 400 bad request when an invalid score is provided
	user.Post("/api/searches.update", map[string]any{"id": search.Id, "score": 2}).Expect(t, http.StatusBadRequest)
	user.Post("/api/searches.update", map[string]any{"id": search.Id}).Expect(t, http.StatusBadRequest)

	// Another user's search is not found.
	other := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "other@other.test", "member")
	testutil.NewClient(t, f.app, f.handler, other).Post("/api/searches.update", map[string]any{"id": search.Id, "score": 1}).Expect(t, http.StatusNotFound)

	// should succeed with status 200 ok and successfully update the query
	if data := user.Post("/api/searches.update", map[string]any{"id": search.Id, "score": 1}).Expect(t, http.StatusOK).Data(); data["score"] != float64(1) {
		t.Fatalf("unexpected search %v", data)
	}
	if data := user.Post("/api/searches.update", map[string]any{"id": search.Id, "score": -1}).Expect(t, http.StatusOK).Data(); data["score"] != float64(-1) {
		t.Fatalf("unexpected search %v", data)
	}
}

func TestSearchesDelete(t *testing.T) {
	f := setup(t)
	search := f.search(t, f.user, "query", "app")
	user := testutil.NewClient(t, f.app, f.handler, f.user)

	// should fail with status 400 bad request when no id or query is provided
	if res := user.Post("/api/searches.delete", nil).Expect(t, http.StatusBadRequest); res.JSON["message"] != "id or query is required" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	// should fail with status 400 bad request when an invalid id is provided
	if res := user.Post("/api/searches.delete", map[string]any{"id": "id"}).Expect(t, http.StatusBadRequest); res.JSON["message"] != "id: Invalid UUID" {
		t.Fatalf("unexpected error %v", res.JSON)
	}

	// Another user cannot delete it.
	other := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "other@other.test", "member")
	testutil.NewClient(t, f.app, f.handler, other).Post("/api/searches.delete", map[string]any{"id": search.Id}).Expect(t, http.StatusOK)
	if f.remaining(t) != 1 {
		t.Fatal("expected the search kept")
	}

	// should succeed with status 200 ok and successfully delete the query
	if res := user.Post("/api/searches.delete", map[string]any{"id": search.Id}).Expect(t, http.StatusOK); res.JSON["success"] != true {
		t.Fatalf("unexpected response %v", res.JSON)
	}
	if f.remaining(t) != 0 {
		t.Fatal("expected the search deleted")
	}

	// Deleting by query removes every search with that text.
	f.search(t, f.user, "again", "app")
	f.search(t, f.user, "again", "api")
	user.Post("/api/searches.delete", map[string]any{"query": "again"}).Expect(t, http.StatusOK)
	if f.remaining(t) != 0 {
		t.Fatal("expected the searches deleted by query")
	}
}
