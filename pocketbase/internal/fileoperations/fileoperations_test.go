package fileoperations_test

// These tests port server/routes/api/fileOperations/fileOperations.test.ts.

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

var testFiles = files.Config{SecretKey: "secret", URL: "https://outline.test", KeyPrefix: "outline"}

type fixture struct {
	t       *testing.T
	app     core.App
	handler http.Handler
	team    *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}, Files: &testFiles}.WithDefaults(app)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited, fileoperations.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	fileoperations.Register(app, deps)
	return &fixture{t: t, app: app, handler: testutil.Handler(t, app), team: testutil.Team(t, app, "Acme")}
}

var users = 0

// user is buildUser, or buildAdmin with the admin role, in team.
func (f *fixture) user(team *core.Record, role string) *core.Record {
	users++
	return testutil.User(f.t, f.app, team, role+strings.Repeat("x", users)+"@acme.test", role)
}

// collection is buildCollection: a collection members can edit, unless
// data says otherwise.
func (f *fixture) collection(data map[string]any) *core.Record {
	full := map[string]any{"name": "Collection", "permission": "read_write", "teamId": f.team.Id, "urlId": urls.NewURLID(), "index": "a"}
	for k, v := range data {
		full[k] = v
	}
	if full["createdById"] == nil {
		full["createdById"] = f.user(f.team, "admin").Id
	}
	return testutil.Save(f.t, f.app, "collections", full)
}

// personal is buildPersonalCollection.
func (f *fixture) personal(owner *core.Record) *core.Record {
	return f.collection(map[string]any{"name": "Personal", "permission": "", "ownerId": owner.Id, "createdById": owner.Id})
}

// doc is buildDocument: a published document in c.
func (f *fixture) doc(c, user *core.Record) *core.Record {
	return testutil.Save(f.t, f.app, "documents", map[string]any{
		"title": "Plan", "urlId": urls.NewURLID(), "teamId": f.team.Id, "outlineCollectionId": c.Id,
		"createdById": user.Id, "lastModifiedById": user.Id, "publishedAt": types.NowDateTime(),
		"content": content.EmptyDoc,
	})
}

// op is buildFileOperation: an export being created, unless data says
// otherwise.
func (f *fixture) op(data map[string]any) *core.Record {
	full := map[string]any{
		"state": "creating", "type": "export", "format": "outline-markdown", "size": 0,
		"key": "uploads/key/to/file.zip", "url": "https://www.urltos3file.com/file.zip", "teamId": f.team.Id,
	}
	for k, v := range data {
		full[k] = v
	}
	return testutil.Save(f.t, f.app, "file_operations", full)
}

func (f *fixture) post(user *core.Record, path string, body map[string]any) testutil.Response {
	f.t.Helper()
	return testutil.NewClient(f.t, f.app, f.handler, user).Post("/api/"+path, body)
}

func (f *fixture) ids(res testutil.Response) []string {
	var out []string
	for _, item := range res.List() {
		out = append(out, item["id"].(string))
	}
	return out
}

// --- fileOperations.info ---------------------------------------------------

func TestInfo(t *testing.T) {
	f := setup(t)
	admin := f.user(f.team, "admin")
	user := f.user(f.team, "member")

	t.Run("returns the file operation", func(t *testing.T) {
		op := f.op(map[string]any{"userId": admin.Id})
		data := f.post(admin, "fileOperations.info", map[string]any{"id": op.Id}).Expect(t, http.StatusOK).Data()
		if data["id"] != op.Id || data["state"] != "creating" {
			t.Fatalf("unexpected file operation %v", data)
		}
	})

	t.Run("a user reads their own export", func(t *testing.T) {
		op := f.op(map[string]any{"userId": user.Id, "outlineCollectionId": f.collection(nil).Id})
		f.post(user, "fileOperations.info", map[string]any{"id": op.Id}).Expect(t, http.StatusOK)
	})

	t.Run("not their export of a collection they lost access to", func(t *testing.T) {
		op := f.op(map[string]any{"userId": user.Id, "outlineCollectionId": f.collection(map[string]any{"permission": ""}).Id})
		f.post(user, "fileOperations.info", map[string]any{"id": op.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("not a demoted admin's own workspace export", func(t *testing.T) {
		op := f.op(map[string]any{"userId": user.Id})
		f.post(user, "fileOperations.info", map[string]any{"id": op.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("not another user's export", func(t *testing.T) {
		op := f.op(map[string]any{"userId": admin.Id})
		f.post(user, "fileOperations.info", map[string]any{"id": op.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("an admin reads another admin's export and imports", func(t *testing.T) {
		other := f.user(f.team, "admin")
		for _, typ := range []string{"export", "import"} {
			op := f.op(map[string]any{"userId": admin.Id, "type": typ})
			if got := f.post(other, "fileOperations.info", map[string]any{"id": op.Id}).Expect(t, http.StatusOK).Data()["id"]; got != op.Id {
				t.Fatalf("%s: unexpected id %v", typ, got)
			}
		}
	})

	t.Run("requires the same workspace", func(t *testing.T) {
		outsider := f.user(testutil.Team(t, f.app, "Other"), "admin")
		op := f.op(map[string]any{"userId": admin.Id})
		f.post(outsider, "fileOperations.info", map[string]any{"id": op.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("a deleted or missing operation is not found", func(t *testing.T) {
		op := f.op(map[string]any{"userId": admin.Id, "deletedAt": types.NowDateTime()})
		f.post(admin, "fileOperations.info", map[string]any{"id": op.Id}).Expect(t, http.StatusNotFound)
		f.post(admin, "fileOperations.info", map[string]any{"id": "0b4f1c1e-0000-4000-8000-000000000000"}).Expect(t, http.StatusNotFound)
	})
}

// --- fileOperations.list ---------------------------------------------------

func TestList(t *testing.T) {
	f := setup(t)
	admin := f.user(f.team, "admin")
	creator := f.user(f.team, "admin")
	c := f.collection(map[string]any{"createdById": creator.Id})
	// createdAt is set on create, so the older operation is dated after.
	workspace := f.op(map[string]any{"userId": admin.Id})
	if _, err := f.app.DB().Update("file_operations", dbx.Params{"createdAt": types.NowDateTime().Add(-time.Minute).String()}, dbx.HashExp{"id": workspace.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	collection := f.op(map[string]any{"userId": creator.Id, "outlineCollectionId": c.Id})
	f.op(map[string]any{"userId": admin.Id, "type": "import"})

	res := f.post(admin, "fileOperations.list", map[string]any{"type": "export"}).Expect(t, http.StatusOK)
	if got := f.ids(res); !slices.Equal(got, []string{collection.Id, workspace.Id}) {
		t.Fatalf("unexpected list %v", got)
	}
	first := res.List()[0]
	if _, ok := first["key"]; ok || first["state"] != "creating" || first["collectionId"] != c.Id || first["name"] != "Collection" {
		t.Fatalf("unexpected file operation %v", first)
	}
	if res.JSON["pagination"].(map[string]any)["total"] != float64(2) {
		t.Fatalf("unexpected pagination %v", res.JSON["pagination"])
	}
	if policies := res.JSON["policies"].([]any); len(policies) != 2 {
		t.Fatalf("unexpected policies %v", policies)
	}

	// A full page counts the rest.
	res = f.post(admin, "fileOperations.list", map[string]any{"type": "export", "limit": 1}).Expect(t, http.StatusOK)
	if len(res.List()) != 1 || res.JSON["pagination"].(map[string]any)["total"] != float64(2) {
		t.Fatalf("unexpected page %v %v", f.ids(res), res.JSON["pagination"])
	}

	// The collection and its creator are presented after they are deleted.
	for _, rec := range []*core.Record{c, creator} {
		rec.Set("deletedAt", types.NowDateTime())
		if err := f.app.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	first = f.post(admin, "fileOperations.list", map[string]any{"type": "export"}).Expect(t, http.StatusOK).List()[0]
	if first["id"] != collection.Id || first["collectionId"] != c.Id || first["name"] != "Collection" || first["user"].(map[string]any)["id"] != creator.Id {
		t.Fatalf("unexpected file operation %v", first)
	}

	// Sorted ascending on request.
	res = f.post(admin, "fileOperations.list", map[string]any{"type": "export", "sort": "createdAt", "direction": "ASC"}).Expect(t, http.StatusOK)
	if got := f.ids(res); !slices.Equal(got, []string{workspace.Id, collection.Id}) {
		t.Fatalf("unexpected order %v", got)
	}
	f.post(admin, "fileOperations.list", map[string]any{"type": "export", "sort": "nope"}).Expect(t, http.StatusBadRequest)
	f.post(admin, "fileOperations.list", map[string]any{}).Expect(t, http.StatusBadRequest)

	// Admins only.
	f.post(f.user(f.team, "member"), "fileOperations.list", map[string]any{"type": "export"}).Expect(t, http.StatusForbidden)
}

// --- fileOperations.redirect -----------------------------------------------

func TestRedirect(t *testing.T) {
	f := setup(t)
	admin := f.user(f.team, "admin")
	user := f.user(f.team, "member")
	complete := func(data map[string]any) *core.Record {
		data["state"] = "complete"
		return f.op(data)
	}
	redirect := func(u *core.Record, op *core.Record, status int) {
		t.Helper()
		res := f.post(u, "fileOperations.redirect", map[string]any{"id": op.Id}).Expect(t, status)
		if status == http.StatusFound && !strings.HasPrefix(res.Header().Get("Location"), "https://outline.test/api/files.get?") {
			t.Fatalf("unexpected location %q", res.Header().Get("Location"))
		}
	}

	t.Run("not before the operation is complete", func(t *testing.T) {
		op := f.op(map[string]any{"userId": admin.Id})
		res := f.post(admin, "fileOperations.redirect", map[string]any{"id": op.Id}).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "export is not complete yet" {
			t.Fatalf("unexpected message %v", res.JSON["message"])
		}
	})

	t.Run("an admin redirects another admin's export", func(t *testing.T) {
		redirect(f.user(f.team, "admin"), complete(map[string]any{"userId": admin.Id}), http.StatusFound)
	})

	t.Run("a user redirects their own export", func(t *testing.T) {
		redirect(user, complete(map[string]any{"userId": user.Id, "outlineCollectionId": f.collection(nil).Id}), http.StatusFound)
	})

	t.Run("not their export of a collection they lost access to", func(t *testing.T) {
		c := f.collection(map[string]any{"permission": ""})
		redirect(user, complete(map[string]any{"userId": user.Id, "outlineCollectionId": c.Id}), http.StatusForbidden)
	})

	t.Run("their export of a private collection they are a member of", func(t *testing.T) {
		c := f.collection(map[string]any{"permission": ""})
		testutil.Save(t, f.app, "user_permissions", map[string]any{
			"outlineCollectionId": c.Id, "userId": user.Id, "permission": "admin", "createdById": user.Id,
		})
		redirect(user, complete(map[string]any{"userId": user.Id, "outlineCollectionId": c.Id}), http.StatusFound)
	})

	t.Run("their own document export", func(t *testing.T) {
		d := f.doc(f.collection(nil), user)
		redirect(user, complete(map[string]any{"userId": user.Id, "documentId": d.Id}), http.StatusFound)
	})

	t.Run("not their document export after losing access", func(t *testing.T) {
		d := f.doc(f.collection(map[string]any{"permission": ""}), admin)
		redirect(user, complete(map[string]any{"userId": user.Id, "documentId": d.Id}), http.StatusForbidden)
	})

	t.Run("not another user's export", func(t *testing.T) {
		redirect(user, complete(map[string]any{"userId": admin.Id}), http.StatusForbidden)
	})

	t.Run("requires the same workspace", func(t *testing.T) {
		outsider := f.user(testutil.Team(t, f.app, "Other"), "admin")
		redirect(outsider, complete(map[string]any{"userId": user.Id}), http.StatusForbidden)
	})

	t.Run("GET with the id in the query", func(t *testing.T) {
		op := complete(map[string]any{"userId": admin.Id})
		req := httptest.NewRequest(http.MethodGet, "/api/fileOperations.redirect?id="+op.Id, nil)
		req.Header.Set("Authorization", "Bearer "+testutil.Session(t, f.app, admin))
		res := httptest.NewRecorder()
		f.handler.ServeHTTP(res, req)
		if res.Code != http.StatusFound {
			t.Fatalf("expected a redirect, got %d: %s", res.Code, res.Body.String())
		}
		f.post(admin, "fileOperations.redirect", map[string]any{}).Expect(t, http.StatusBadRequest)

		// A POST reads the query's id without one in the body, and an
		// invalid query id is refused even with one, as Node validates both.
		f.post(admin, "fileOperations.redirect?id="+op.Id, map[string]any{}).Expect(t, http.StatusFound)
		f.post(admin, "fileOperations.redirect?id=nope", map[string]any{"id": op.Id}).Expect(t, http.StatusBadRequest)
	})
}

// --- fileOperations.delete -------------------------------------------------

func TestDelete(t *testing.T) {
	for _, state := range []string{"complete", "error", "expired"} {
		t.Run("deletes a "+state+" export", func(t *testing.T) {
			f := setup(t)
			admin := f.user(f.team, "admin")
			op := f.op(map[string]any{"userId": admin.Id, "state": state})
			storage := files.NewStorage(f.app, testFiles.KeyPrefix)
			if err := storage.Store(op.GetString("key"), []byte("zip")); err != nil {
				t.Fatal(err)
			}
			f.post(admin, "fileOperations.delete", map[string]any{"id": op.Id}).Expect(t, http.StatusOK)
			if n, _ := f.app.CountRecords("events", dbx.HashExp{"name": "fileOperations.delete", "teamId": f.team.Id}); n != 1 {
				t.Fatalf("expected one fileOperations.delete event, got %d", n)
			}
			if n, _ := f.app.CountRecords("file_operations", dbx.HashExp{"teamId": f.team.Id, "deletedAt": ""}); n != 0 {
				t.Fatalf("expected no file operations, got %d", n)
			}
			if ok, _ := storage.Exists(op.GetString("key")); ok {
				t.Fatal("expected the file to be deleted")
			}
		})
	}

	t.Run("not an export in a non-terminal state", func(t *testing.T) {
		f := setup(t)
		admin := f.user(f.team, "admin")
		op := f.op(map[string]any{"userId": admin.Id})
		f.post(admin, "fileOperations.delete", map[string]any{"id": op.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("requires the same workspace", func(t *testing.T) {
		f := setup(t)
		op := f.op(map[string]any{"userId": f.user(f.team, "member").Id})
		outsider := f.user(testutil.Team(t, f.app, "Other"), "admin")
		f.post(outsider, "fileOperations.delete", map[string]any{"id": op.Id}).Expect(t, http.StatusForbidden)
	})
}

// --- personal collection exports -------------------------------------------

func TestPersonalCollectionExportsAreHiddenFromAdmins(t *testing.T) {
	f := setup(t)
	admin := f.user(f.team, "admin")
	owner := f.user(f.team, "member")
	personal := f.personal(owner)
	d := f.doc(personal, owner)
	collectionExport := f.op(map[string]any{"state": "complete", "userId": owner.Id, "outlineCollectionId": personal.Id})
	documentExport := f.op(map[string]any{"state": "complete", "userId": owner.Id, "documentId": d.Id})
	workspaceExport := f.op(map[string]any{"state": "complete", "userId": admin.Id})

	res := f.post(admin, "fileOperations.list", map[string]any{"type": "export"}).Expect(t, http.StatusOK)
	if got := f.ids(res); !slices.Equal(got, []string{workspaceExport.Id}) {
		t.Fatalf("unexpected list %v", got)
	}
	for _, op := range []*core.Record{collectionExport, documentExport} {
		f.post(admin, "fileOperations.info", map[string]any{"id": op.Id}).Expect(t, http.StatusForbidden)
		f.post(admin, "fileOperations.redirect", map[string]any{"id": op.Id}).Expect(t, http.StatusForbidden)
		f.post(owner, "fileOperations.redirect", map[string]any{"id": op.Id}).Expect(t, http.StatusFound)
	}
}

func TestDocumentExportStaysPrivateAfterTheDocumentMoves(t *testing.T) {
	f := setup(t)
	admin := f.user(f.team, "admin")
	owner := f.user(f.team, "member")
	personal := f.personal(owner)
	shared := f.collection(map[string]any{"createdById": owner.Id})
	d := f.doc(personal, owner)

	// documents.export with includeChildDocuments is FileOperation.createExport.
	c := testutil.NewClient(t, f.app, f.handler, owner)
	c.Header.Set("Accept", "text/markdown")
	data := c.Post("/api/documents.export", map[string]any{"id": d.Id, "includeChildDocuments": true}).Expect(t, http.StatusOK).Data()
	op, err := f.app.FindRecordById("file_operations", data["fileOperation"].(map[string]any)["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	options := map[string]any{}
	_ = op.UnmarshalJSONField("options", &options)
	if options["personalOwnerId"] != owner.Id {
		t.Fatalf("unexpected options %v", options)
	}
	op.Set("state", "complete")
	d.Set("outlineCollectionId", shared.Id)
	for _, rec := range []*core.Record{op, d} {
		if err := f.app.Save(rec); err != nil {
			t.Fatal(err)
		}
	}

	res := f.post(admin, "fileOperations.list", map[string]any{"type": "export"}).Expect(t, http.StatusOK)
	if slices.Contains(f.ids(res), op.Id) {
		t.Fatal("expected the export to stay hidden from admins")
	}
	f.post(admin, "fileOperations.redirect", map[string]any{"id": op.Id}).Expect(t, http.StatusForbidden)
	f.post(owner, "fileOperations.redirect", map[string]any{"id": op.Id}).Expect(t, http.StatusFound)
}
