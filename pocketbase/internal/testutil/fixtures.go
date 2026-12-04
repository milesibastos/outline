package testutil

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Collection creates a collection in creator's workspace. An empty
// permission makes it private to its members.
func Collection(t testing.TB, app core.App, creator *core.Record, name, permission string) *core.Record {
	return Save(t, app, "collections", map[string]any{
		"name": name, "permission": permission, "teamId": creator.GetString("teamId"),
		"createdById": creator.Id, "urlId": urls.NewURLID(),
	})
}

// Document creates a published document by creator in collection c (none
// when c is nil), with extra columns.
func Document(t testing.TB, app core.App, c, creator *core.Record, title string, extra map[string]any) *core.Record {
	data := map[string]any{
		"title":            title,
		"urlId":            urls.NewURLID(),
		"teamId":           creator.GetString("teamId"),
		"createdById":      creator.Id,
		"lastModifiedById": creator.Id,
		"publishedAt":      types.NowDateTime(),
		"content":          content.EmptyDoc,
	}
	if c != nil {
		data["outlineCollectionId"] = c.Id
	}
	for k, v := range extra {
		data[k] = v
	}
	return Save(t, app, "documents", data)
}

// Anonymous returns a client that calls handler without signing in.
func Anonymous(t testing.TB, handler http.Handler) *Client {
	return &Client{t: t, handler: handler, Header: http.Header{}}
}

// Count counts the records of collection that match where.
func Count(t testing.TB, app core.App, collection string, where ...dbx.Expression) int {
	t.Helper()
	n, err := app.CountRecords(collection, where...)
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

// ExpectError fails the test unless the response is an error with the
// status and message.
func (r Response) ExpectError(t testing.TB, status int, message string) Response {
	t.Helper()
	r.Expect(t, status)
	if r.JSON["message"] != message {
		t.Fatalf("expected error %q, got %v", message, r.JSON["message"])
	}
	return r
}

// Get sends a GET request to path, which carries its query string.
func (c *Client) Get(path string) Response {
	c.t.Helper()
	return c.do(httptest.NewRequest(http.MethodGet, path, nil))
}

// Set saves the record with field set to value.
func Set(t testing.TB, app core.App, r *core.Record, field string, value any) {
	t.Helper()
	r.Set(field, value)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
}
