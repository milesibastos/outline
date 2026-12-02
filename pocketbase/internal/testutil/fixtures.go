package testutil

import (
	"net/http"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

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
