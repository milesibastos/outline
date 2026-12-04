package imports_test

// Mirrors server/routes/api/imports/imports.test.ts.

import (
	"errors"
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/imports"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/records"
)

type fixture struct {
	app           core.App
	handler       http.Handler
	events        *testutil.Events
	team          *core.Record
	admin, member *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, events: &testutil.Events{}}
	deps := service.Deps{Events: f.events}.WithDefaults(app)
	events.Register(app, deps.Events, collections.Audited...)
	imports.Register(app, deps)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) as(t *testing.T, u *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, u)
}

// attachment is buildAttachment: an upload of the admin's.
func (f *fixture) attachment(t *testing.T) *core.Record {
	return testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": f.team.Id, "userId": f.admin.Id, "key": "uploads/" + f.admin.Id + "/" + uuid.NewString() + "/export.zip",
		"contentType": "application/zip", "size": 10, "acl": "private",
	})
}

// imp is buildImport: a Notion import of the admin's, in progress unless
// data says otherwise.
func (f *fixture) imp(t *testing.T, data map[string]any) *core.Record {
	rec := map[string]any{
		"name": "Test", "service": "notion", "state": "in_progress", "input": []any{},
		"createdById": f.admin.Id, "teamId": f.team.Id,
	}
	for k, v := range data {
		rec[k] = v
	}
	return testutil.Save(t, f.app, imports.Collection, rec)
}

func TestCreateFromUploadedFile(t *testing.T) {
	f := setup(t)
	a := f.attachment(t)
	res := f.as(t, f.admin).Post("/api/imports.create", map[string]any{"attachmentId": a.Id, "service": "markdown"}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["state"] != "created" || data["service"] != "markdown" || data["name"] != "export.zip" {
		t.Fatalf("data = %v", data)
	}
	if data["createdBy"].(map[string]any)["id"] != f.admin.Id {
		t.Fatalf("createdBy = %v", data["createdBy"])
	}
	rec, err := f.app.FindRecordById(imports.Collection, data["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	var scratch map[string]any
	_ = rec.UnmarshalJSONField("scratch", &scratch)
	if scratch["storageKey"] != a.GetString("key") {
		t.Fatalf("scratch = %v", scratch)
	}
	if !f.events.Has("imports.create") {
		t.Fatal("imports.create was not published")
	}
}

func TestCreateRejectsUnknownService(t *testing.T) {
	f := setup(t)
	a := f.attachment(t)
	f.as(t, f.admin).Post("/api/imports.create", map[string]any{"attachmentId": a.Id, "service": "unknown"}).Expect(t, http.StatusBadRequest)
}

func TestCreateRejectsIntegrationOfAnotherType(t *testing.T) {
	f := setup(t)
	i := testutil.Save(t, f.app, "integrations", map[string]any{
		"teamId": f.team.Id, "userId": f.admin.Id, "service": "slack", "type": "post",
	})
	f.as(t, f.admin).Post("/api/imports.create", map[string]any{
		"integrationId": i.Id, "service": "notion",
		"input": []any{map[string]any{"externalId": "abc", "permission": "read"}},
	}).Expect(t, http.StatusBadRequest)
}

func TestCreateFromIntegration(t *testing.T) {
	f := setup(t)
	i := testutil.Save(t, f.app, "integrations", map[string]any{
		"teamId": f.team.Id, "userId": f.admin.Id, "service": "notion", "type": "import",
		"settings": map[string]any{"externalWorkspace": map[string]any{"id": "w", "name": "Acme Notion"}},
	})
	res := f.as(t, f.admin).Post("/api/imports.create", map[string]any{
		"integrationId": i.Id, "service": "notion",
		"input": []any{map[string]any{"permission": "read", "extra": true}},
	}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["name"] != "Acme Notion" {
		t.Fatalf("data = %v", data)
	}
	rec, _ := f.app.FindRecordById(imports.Collection, data["id"].(string))
	if got := rec.GetString("input"); got != `[{"permission":"read"}]` {
		t.Fatalf("input = %s", got)
	}
}

func TestCreateRejectsInvalidInputItems(t *testing.T) {
	f := setup(t)
	i := testutil.Save(t, f.app, "integrations", map[string]any{
		"teamId": f.team.Id, "userId": f.admin.Id, "service": "notion", "type": "import",
		"settings": map[string]any{"externalWorkspace": map[string]any{"id": "w", "name": "Acme Notion"}},
	})
	for _, item := range []any{nil, "page", []any{}} {
		f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"integrationId": i.Id, "service": "notion", "input": []any{item},
		}).Expect(t, http.StatusBadRequest)
	}
}

func TestCreateRejectsNameWithURL(t *testing.T) {
	f := setup(t)
	i := testutil.Save(t, f.app, "integrations", map[string]any{
		"teamId": f.team.Id, "userId": f.admin.Id, "service": "notion", "type": "import",
		"settings": map[string]any{"externalWorkspace": map[string]any{"id": "w", "name": "See https://example.com"}},
	})
	f.as(t, f.admin).Post("/api/imports.create", map[string]any{
		"integrationId": i.Id, "service": "notion", "input": []any{map[string]any{}},
	}).Expect(t, http.StatusBadRequest)

	// The rule is the model's, so every writer of an import gets it.
	rec, err := records.NewIn(f.app, imports.Collection)
	if err != nil {
		t.Fatal(err)
	}
	rec.Load(map[string]any{
		"name": "www.example.com/export", "service": "json", "state": "completed", "input": []any{},
		"createdById": f.admin.Id, "teamId": f.team.Id,
	})
	var apiErr *api.Error
	if err := f.app.Save(rec); !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want a validation error", err)
	}
}

func TestCreateRequiresAuthentication(t *testing.T) {
	f := setup(t)
	testutil.Anonymous(t, f.handler).Post("/api/imports.create", nil).Expect(t, http.StatusUnauthorized)
}

func TestCreateRequiresAdmin(t *testing.T) {
	f := setup(t)
	f.as(t, f.member).Post("/api/imports.create", nil).Expect(t, http.StatusForbidden)
}

func TestCreateRefusesSecondImportInProgress(t *testing.T) {
	f := setup(t)
	f.imp(t, nil)
	a := f.attachment(t)
	f.as(t, f.admin).Post("/api/imports.create", map[string]any{"attachmentId": a.Id, "service": "json"}).Expect(t, http.StatusUnprocessableEntity)

	// A finished import does not block a new one.
	other := testutil.Team(t, f.app, "Other")
	otherAdmin := testutil.User(t, f.app, other, "admin@other.test", "admin")
	testutil.Save(t, f.app, imports.Collection, map[string]any{
		"name": "Done", "service": "json", "state": "completed", "input": []any{}, "createdById": otherAdmin.Id, "teamId": other.Id,
	})
	oa := testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": other.Id, "userId": otherAdmin.Id, "key": "uploads/x/y/z.zip", "contentType": "application/zip", "size": 1, "acl": "private",
	})
	f.as(t, otherAdmin).Post("/api/imports.create", map[string]any{"attachmentId": oa.Id, "service": "json"}).Expect(t, http.StatusOK)
}

// Without auditing, nothing else wraps the create in a transaction, so the
// check takes one itself.
func TestCheckInProgressWithoutAuditing(t *testing.T) {
	app := testutil.App(t)
	imports.Register(app, service.Deps{}.WithDefaults(app))
	team := testutil.Team(t, app, "Acme")
	admin := testutil.User(t, app, team, "admin@acme.test", "admin")
	running := map[string]any{"name": "One", "service": "json", "state": "in_progress", "input": []any{}, "createdById": admin.Id, "teamId": team.Id}
	testutil.Save(t, app, imports.Collection, running)
	rec, err := records.NewIn(app, imports.Collection)
	if err != nil {
		t.Fatal(err)
	}
	rec.Load(running)
	var apiErr *api.Error
	if err := app.Save(rec); !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("err = %v, want unprocessable_entity", err)
	}
	if n, err := app.CountRecords(imports.Collection); err != nil || n != 1 {
		t.Fatalf("imports = %d (%v), want the first one only", n, err)
	}
}

func TestCreateDestination(t *testing.T) {
	f := setup(t)
	c := testutil.Collection(t, f.app, f.admin, "Shared", "read_write")
	doc := testutil.Document(t, f.app, c, f.admin, "Parent", nil)

	t.Run("collection", func(t *testing.T) {
		t.Cleanup(func() { f.cancelAll(t) })
		res := f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "json", "attachmentId": f.attachment(t).Id, "collectionId": c.Id,
		}).Expect(t, http.StatusOK)
		data := res.Data()
		if data["collectionId"] != c.Id || data["documentId"] != nil {
			t.Fatalf("data = %v", data)
		}
	})

	t.Run("document", func(t *testing.T) {
		t.Cleanup(func() { f.cancelAll(t) })
		res := f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "json", "attachmentId": f.attachment(t).Id, "documentId": doc.Id,
		}).Expect(t, http.StatusOK)
		data := res.Data()
		if data["documentId"] != doc.Id || data["collectionId"] != nil {
			t.Fatalf("data = %v", data)
		}
	})

	t.Run("null destination", func(t *testing.T) {
		f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "json", "attachmentId": f.attachment(t).Id, "collectionId": nil,
		}).Expect(t, http.StatusBadRequest)
	})

	t.Run("both", func(t *testing.T) {
		f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "json", "attachmentId": f.attachment(t).Id, "collectionId": c.Id, "documentId": doc.Id,
		}).Expect(t, http.StatusBadRequest)
	})

	t.Run("permission with a destination", func(t *testing.T) {
		f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "json", "attachmentId": f.attachment(t).Id, "collectionId": c.Id, "permission": "read",
		}).Expect(t, http.StatusBadRequest)
	})

	t.Run("private collection", func(t *testing.T) {
		other := testutil.User(t, f.app, f.team, "other@acme.test", "member")
		private := testutil.Collection(t, f.app, other, "Private", "")
		f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "json", "attachmentId": f.attachment(t).Id, "collectionId": private.Id,
		}).Expect(t, http.StatusForbidden)
	})

	t.Run("archived document", func(t *testing.T) {
		archived := testutil.Document(t, f.app, c, f.admin, "Archived", map[string]any{"archivedAt": types.NowDateTime()})
		f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "markdown", "attachmentId": f.attachment(t).Id, "documentId": archived.Id,
		}).Expect(t, http.StatusForbidden)
	})

	t.Run("template", func(t *testing.T) {
		template := testutil.Document(t, f.app, c, f.admin, "Template", map[string]any{"template": true})
		f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "markdown", "attachmentId": f.attachment(t).Id, "documentId": template.Id,
		}).Expect(t, http.StatusNotFound)
	})

	t.Run("document in another team", func(t *testing.T) {
		other := testutil.Team(t, f.app, "Other")
		otherUser := testutil.User(t, f.app, other, "user@other.test", "admin")
		foreign := testutil.Document(t, f.app, testutil.Collection(t, f.app, otherUser, "Theirs", "read_write"), otherUser, "Theirs", nil)
		f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "markdown", "attachmentId": f.attachment(t).Id, "documentId": foreign.Id,
		}).Expect(t, http.StatusForbidden)
	})

	t.Run("draft", func(t *testing.T) {
		draft := testutil.Document(t, f.app, c, f.admin, "Draft", map[string]any{"publishedAt": ""})
		f.as(t, f.admin).Post("/api/imports.create", map[string]any{
			"service": "json", "attachmentId": f.attachment(t).Id, "documentId": draft.Id,
		}).Expect(t, http.StatusForbidden)
	})
}

// cancelAll ends the team's running imports, so the next one can start.
func (f *fixture) cancelAll(t *testing.T) {
	t.Helper()
	if _, err := f.app.DB().NewQuery("UPDATE imports SET state = 'canceled'").Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestList(t *testing.T) {
	f := setup(t)
	f.imp(t, map[string]any{"state": "completed", "deletedAt": types.NowDateTime()})
	one := f.imp(t, map[string]any{"state": "completed"})
	two := f.imp(t, nil)
	res := f.as(t, f.admin).Post("/api/imports.list", map[string]any{"service": "notion"}).Expect(t, http.StatusOK)
	list := res.List()
	if len(list) != 2 {
		t.Fatalf("list = %v", list)
	}
	ids := map[any]bool{list[0]["id"]: true, list[1]["id"]: true}
	if !ids[one.Id] || !ids[two.Id] {
		t.Fatalf("list = %v", list)
	}
	f.as(t, f.admin).Post("/api/imports.list", map[string]any{"sort": "name"}).Expect(t, http.StatusBadRequest)
}

func TestListRequiresAuthentication(t *testing.T) {
	f := setup(t)
	testutil.Anonymous(t, f.handler).Post("/api/imports.list", nil).Expect(t, http.StatusUnauthorized)
}

func TestListRequiresAdmin(t *testing.T) {
	f := setup(t)
	f.as(t, f.member).Post("/api/imports.list", nil).Expect(t, http.StatusForbidden)
}

func TestInfo(t *testing.T) {
	f := setup(t)
	imp := f.imp(t, nil)
	res := f.as(t, f.admin).Post("/api/imports.info", map[string]any{"id": imp.Id}).Expect(t, http.StatusOK)
	if res.Data()["id"] != imp.Id {
		t.Fatalf("data = %v", res.Data())
	}
	testutil.Anonymous(t, f.handler).Post("/api/imports.info", nil).Expect(t, http.StatusUnauthorized)
	f.as(t, f.member).Post("/api/imports.info", nil).Expect(t, http.StatusForbidden)
}

func TestDelete(t *testing.T) {
	for _, state := range []string{"completed", "errored", "canceled"} {
		t.Run(state, func(t *testing.T) {
			f := setup(t)
			imp := f.imp(t, map[string]any{"state": state})
			res := f.as(t, f.admin).Post("/api/imports.delete", map[string]any{"id": imp.Id}).Expect(t, http.StatusOK)
			if res.JSON["success"] != true {
				t.Fatalf("body = %v", res.JSON)
			}
			if !f.events.Has("imports.delete") {
				t.Fatal("imports.delete was not published")
			}
			f.as(t, f.admin).Post("/api/imports.info", map[string]any{"id": imp.Id}).Expect(t, http.StatusNotFound)
		})
	}
}

func TestDeleteRefusesRunningImport(t *testing.T) {
	f := setup(t)
	imp := f.imp(t, nil)
	f.as(t, f.admin).Post("/api/imports.delete", map[string]any{"id": imp.Id}).Expect(t, http.StatusForbidden)
	testutil.Anonymous(t, f.handler).Post("/api/imports.delete", nil).Expect(t, http.StatusUnauthorized)
	f.as(t, f.member).Post("/api/imports.delete", nil).Expect(t, http.StatusForbidden)
}

func TestCancel(t *testing.T) {
	f := setup(t)
	imp := f.imp(t, nil)
	res := f.as(t, f.admin).Post("/api/imports.cancel", map[string]any{"id": imp.Id}).Expect(t, http.StatusOK)
	if data := res.Data(); data["id"] != imp.Id || data["state"] != "canceled" {
		t.Fatalf("data = %v", data)
	}
	if !f.events.Has("imports.update") {
		t.Fatal("imports.update was not published")
	}
}

func TestCancelRefusesFinishedImport(t *testing.T) {
	f := setup(t)
	imp := f.imp(t, map[string]any{"state": "completed"})
	f.as(t, f.admin).Post("/api/imports.cancel", map[string]any{"id": imp.Id}).Expect(t, http.StatusForbidden)

	// Only the admin who started an import cancels it.
	other := testutil.User(t, f.app, f.team, "admin2@acme.test", "admin")
	running := f.imp(t, map[string]any{"createdById": other.Id, "state": "created"})
	f.as(t, f.admin).Post("/api/imports.cancel", map[string]any{"id": running.Id}).Expect(t, http.StatusForbidden)

	testutil.Anonymous(t, f.handler).Post("/api/imports.cancel", nil).Expect(t, http.StatusUnauthorized)
	f.as(t, f.member).Post("/api/imports.cancel", nil).Expect(t, http.StatusForbidden)
}
