package shares_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// fixture is a workspace with an admin, a member and a viewer, wired as in
// main.go, and a user of another workspace.
type fixture struct {
	app     core.App
	handler http.Handler
	events  *testutil.Events
	team    *core.Record

	admin, member, viewer, stranger *core.Record

	// open is a collection every member can edit.
	open *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	pub := &testutil.Events{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}, Events: pub}.WithDefaults(app)
	deps.Auth.URL = "http://outline.test"
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	shares.Register(app, deps, shares.Config{Files: files.Config{URL: "http://outline.test", SecretKey: "secret"}})

	f := &fixture{app: app, handler: testutil.Handler(t, app), events: pub}

	// Self-hosted, public links are for the newest workspace, so the other
	// one is dated earlier: both can be created in the same millisecond.
	other := testutil.Team(t, app, "Other")
	if _, err := app.DB().Update("teams", dbx.Params{"createdAt": "2000-01-01 00:00:00.000Z"}, dbx.HashExp{"id": other.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	f.stranger = testutil.User(t, app, other, "stranger@other.test", "admin")
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.viewer = testutil.User(t, app, f.team, "viewer@acme.test", "viewer")
	f.open = f.collection(t, f.admin, "Open", "read_write")
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

// collection creates a collection through the API, so its creator is an
// admin member of it. permission "" makes it private.
func (f *fixture) collection(t *testing.T, user *core.Record, name, permission string) *core.Record {
	t.Helper()
	body := map[string]any{"name": name}
	if permission != "" {
		body["permission"] = permission
	}
	id := f.as(t, user).Post("/api/collections.create", body).Expect(t, http.StatusOK).Data()["id"].(string)
	return f.find(t, "collections", id)
}

// attachment saves an attachment of the workspace at key.
func (f *fixture) attachment(t *testing.T, id, key string) {
	t.Helper()
	testutil.Save(t, f.app, "attachments", map[string]any{
		"id": id, "teamId": f.team.Id, "userId": f.member.Id, "key": key, "contentType": "image/png", "size": 1, "acl": "private",
	})
}

// addMember gives user a permission on collection c.
func (f *fixture) addMember(t *testing.T, c, user *core.Record, permission string) {
	t.Helper()
	f.as(t, f.admin).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": user.Id, "permission": permission}).Expect(t, http.StatusOK)
}

var urlIDs = 0

// doc creates a published document in c (nil for none) by user, with
// extra columns. The document hooks add it to c's structure.
func (f *fixture) doc(t *testing.T, c, user *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	urlIDs++
	data := map[string]any{
		"title":            fmt.Sprintf("Doc %d", urlIDs),
		"urlId":            fmt.Sprintf("doc%07d", urlIDs),
		"teamId":           user.GetString("teamId"),
		"createdById":      user.Id,
		"lastModifiedById": user.Id,
		"publishedAt":      types.NowDateTime(),
		"content":          content.EmptyDoc,
	}
	if c != nil {
		data["outlineCollectionId"] = c.Id
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "documents", data)
}

// share saves a share as buildShare does: published unless overridden.
func (f *fixture) share(t *testing.T, user *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"teamId": user.GetString("teamId"), "userId": user.Id, "published": true}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "shares", data)
}

func (f *fixture) find(t *testing.T, collection, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// get sends a GET request without a session.
func (f *fixture) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

// expectMessage fails unless the error response has the message.
func expectMessage(t *testing.T, res testutil.Response, message string) {
	t.Helper()
	if res.JSON["message"] != message {
		t.Fatalf("expected message %q, got %v", message, res.JSON["message"])
	}
}

// ids returns the id of each item of a list.
func ids(items []map[string]any) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i], _ = it["id"].(string)
	}
	return out
}

// shareList returns data.shares of a shares.info response.
func shareList(res testutil.Response) []map[string]any {
	items, _ := res.Data()["shares"].([]any)
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i], _ = it.(map[string]any)
	}
	return out
}

// policies returns the response's policies by id.
func policies(res testutil.Response) map[string]map[string]any {
	out := map[string]map[string]any{}
	items, _ := res.JSON["policies"].([]any)
	for _, it := range items {
		p, _ := it.(map[string]any)
		out[p["id"].(string)], _ = p["abilities"].(map[string]any)
	}
	return out
}
