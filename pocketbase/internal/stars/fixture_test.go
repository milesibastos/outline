package stars_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/stars"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// fixture is a workspace with an admin, a member and a user of another
// workspace, wired as in main.go.
type fixture struct {
	app     core.App
	handler http.Handler
	team    *core.Record

	admin, member, stranger *core.Record

	// open is a collection every member can edit; closed a private one only
	// admin belongs to.
	open, closed *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}}.WithDefaults(app)
	repo.RegisterHooks(app, deps.Events)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	stars.Register(app, deps)

	f := &fixture{app: app, handler: testutil.Handler(t, app)}
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.stranger = testutil.User(t, app, testutil.Team(t, app, "Other"), "stranger@other.test", "admin")
	f.open = f.collection(t, f.admin, "Open", "read_write")
	f.closed = f.collection(t, f.admin, "Closed", "")
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

// anonymous posts to path without signing in.
func (f *fixture) anonymous(t *testing.T, path string) testutil.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	res := testutil.Response{ResponseRecorder: rec}
	_ = json.Unmarshal(rec.Body.Bytes(), &res.JSON)
	return res.Expect(t, http.StatusUnauthorized)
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
	rec, err := f.app.FindRecordById("collections", id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

var urlIDs = 0

// doc creates a published document in c (nil for none) by user, with
// extra columns, and adds it to c's structure.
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
	d := testutil.Save(t, f.app, "documents", data)
	if c != nil && d.GetString("publishedAt") != "" {
		c, _ = f.app.FindRecordById("collections", c.Id)
		var nodes []map[string]any
		_ = c.UnmarshalJSONField("documentStructure", &nodes)
		nodes = append(nodes, map[string]any{"id": d.Id, "title": d.GetString("title"), "url": "/doc/x-" + d.GetString("urlId"), "children": []any{}})
		c.Set("documentStructure", nodes)
		if err := f.app.Save(c); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// draft creates a draft document in c by user.
func (f *fixture) draft(t *testing.T, c, user *core.Record) *core.Record {
	return f.doc(t, c, user, map[string]any{"publishedAt": ""})
}

// pin saves a pin as buildPin does, at the end of its destination.
func (f *fixture) pin(t *testing.T, d *core.Record, collectionID, index string) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, "pins", map[string]any{
		"documentId": d.Id, "outlineCollectionId": collectionID, "teamId": d.GetString("teamId"),
		"createdById": d.GetString("createdById"), "index": index,
	})
}

// star saves a star as buildStar does.
func (f *fixture) star(t *testing.T, user, d *core.Record, index string) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, "stars", map[string]any{"userId": user.Id, "documentId": d.Id, "index": index})
}

func (f *fixture) count(t *testing.T, collection string, where dbx.HashExp) int {
	t.Helper()
	n, err := f.app.CountRecords(collection, where)
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

// expectMessage fails unless the error response has the message.
func expectMessage(t *testing.T, res testutil.Response, message string) {
	t.Helper()
	if res.JSON["message"] != message {
		t.Fatalf("expected message %q, got %v", message, res.JSON["message"])
	}
}

// ids returns the id of each item of a list.
func ids(items any) []string {
	list, _ := items.([]any)
	out := make([]string, len(list))
	for i, it := range list {
		out[i], _ = it.(map[string]any)["id"].(string)
	}
	return out
}

func (f *fixture) find(t *testing.T, collection, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// touch sets a document's updatedAt, which record.Set ignores (autodate).
func (f *fixture) touch(t *testing.T, d *core.Record, updatedAt string) {
	t.Helper()
	if _, err := f.app.DB().Update("documents", dbx.Params{"updatedAt": updatedAt}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
}
