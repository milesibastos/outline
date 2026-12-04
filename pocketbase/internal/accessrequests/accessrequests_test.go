package accessrequests_test

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/accessrequests"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ported from server/routes/api/accessRequests/accessRequests.test.ts.

type fixture struct {
	app                              core.App
	handler                          http.Handler
	team                             *core.Record
	admin, owner, requester, manager *core.Record
	outsider                         *core.Record
	open, private                    *core.Record
	openDoc, privateDoc, managedDoc  *core.Record
	managed                          *core.Record
}

var urlIDs int

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}}.WithDefaults(app)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	accessrequests.Register(app, deps)

	f := &fixture{app: app}
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.owner = testutil.User(t, app, f.team, "owner@acme.test", "member")
	f.requester = testutil.User(t, app, f.team, "requester@acme.test", "member")
	f.manager = testutil.User(t, app, f.team, "manager@acme.test", "member")
	f.outsider = testutil.User(t, app, testutil.Team(t, app, "Other"), "outsider@other.test", "admin")

	f.open = f.collection(t, "read_write")
	f.private = f.collection(t, "")
	f.managed = f.collection(t, "")
	testutil.Save(t, app, "user_permissions", map[string]any{
		"userId": f.manager.Id, "outlineCollectionId": f.managed.Id, "createdById": f.manager.Id, "permission": "admin",
	})
	f.openDoc = f.doc(t, f.open, f.admin)
	f.privateDoc = f.doc(t, f.private, f.owner)
	f.managedDoc = f.doc(t, f.managed, f.manager)
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) collection(t *testing.T, permission string) *core.Record {
	urlIDs++
	return testutil.Save(t, f.app, "collections", map[string]any{
		"name": "Collection", "urlId": fmt.Sprintf("col%07d", urlIDs), "teamId": f.team.Id,
		"createdById": f.admin.Id, "permission": permission,
	})
}

func (f *fixture) doc(t *testing.T, c, user *core.Record) *core.Record {
	urlIDs++
	return testutil.Save(t, f.app, "documents", map[string]any{
		"title": "Doc", "urlId": fmt.Sprintf("doc%07d", urlIDs), "teamId": f.team.Id, "outlineCollectionId": c.Id,
		"createdById": user.Id, "lastModifiedById": user.Id, "publishedAt": types.NowDateTime(), "content": content.EmptyDoc,
	})
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

func (f *fixture) request(t *testing.T, doc *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"documentId": doc.Id, "userId": f.requester.Id, "teamId": f.team.Id, "status": "pending"}
	maps.Copy(data, extra)
	return testutil.Save(t, f.app, "access_requests", data)
}

// membership returns the user's membership on the document, or nil when
// there is none. Other errors fail the test, so a broken lookup cannot pass
// for a missing membership.
func (f *fixture) membership(t *testing.T, doc *core.Record, user *core.Record) *core.Record {
	t.Helper()
	m, err := f.app.FindFirstRecordByFilter("user_permissions", "documentId = {:d} && userId = {:u}", dbx.Params{"d": doc.Id, "u": user.Id})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("membership lookup: %v", err)
	}
	return m
}

func (f *fixture) unauthenticated(t *testing.T, path string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte("{}")))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("%s: expected 401, got %d", path, rec.Code)
	}
}

func TestAccessRequestsCreate(t *testing.T) {
	f := setup(t)
	requester := f.as(t, f.requester)
	f.unauthenticated(t, "/api/accessRequests.create")

	// should require id
	res := requester.Post("/api/accessRequests.create", nil).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "documentId: Must be a valid UUID or slug" {
		t.Fatalf("unexpected message: %v", res.JSON["message"])
	}

	// should return 404 for non-existent document
	res = requester.Post("/api/accessRequests.create", map[string]any{"documentId": "a8f22c38-f4eb-4909-8c30-b927af36c5f3"}).Expect(t, http.StatusNotFound)
	if res.JSON["message"] != "Resource not found" {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}

	// should reject if user already has access
	requester.Post("/api/accessRequests.create", map[string]any{"documentId": f.openDoc.Id}).Expect(t, http.StatusBadRequest)

	// should create access request for a document, by urlId too
	res = requester.Post("/api/accessRequests.create", map[string]any{"documentId": f.privateDoc.GetString("urlId")}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["documentId"] != f.privateDoc.Id || data["userId"] != f.requester.Id || data["status"] != "pending" ||
		data["user"].(map[string]any)["id"] != f.requester.Id {
		t.Fatalf("unexpected request %v", data)
	}
	if p := res.JSON["policies"].([]any)[0].(map[string]any)["abilities"].(map[string]any); p["read"] != true {
		t.Fatalf("the requester reads their request: %v", p)
	}
	if n, _ := f.app.CountRecords("events", dbx.HashExp{"name": "access_requests.create", "modelId": data["id"]}); n != 1 {
		t.Fatal("expected an access_requests.create event")
	}

	// should not allow new request if pending exists
	requester.Post("/api/accessRequests.create", map[string]any{"documentId": f.privateDoc.Id}).Expect(t, http.StatusBadRequest)
	if n, _ := f.app.CountRecords("access_requests", dbx.HashExp{"documentId": f.privateDoc.Id, "userId": f.requester.Id}); n != 1 {
		t.Fatalf("expected one request, got %d", n)
	}

	// should allow creating new request after previous was dismissed
	dismissed := f.request(t, f.managedDoc, map[string]any{"status": "dismissed", "responderId": f.admin.Id, "respondedAt": types.NowDateTime()})
	data = requester.Post("/api/accessRequests.create", map[string]any{"documentId": f.managedDoc.Id}).Expect(t, http.StatusOK).Data()
	if data["id"] == dismissed.Id || data["status"] != "pending" {
		t.Fatalf("unexpected request %v", data)
	}

	// A document of another workspace is not found.
	f.as(t, f.outsider).Post("/api/accessRequests.create", map[string]any{"documentId": f.privateDoc.Id}).Expect(t, http.StatusNotFound)
}

func TestAccessRequestsInfo(t *testing.T) {
	f := setup(t)
	requester := f.as(t, f.requester)
	f.unauthenticated(t, "/api/accessRequests.info")

	// should fail if both id and documentId are missing
	requester.Post("/api/accessRequests.info", nil).Expect(t, http.StatusBadRequest)

	// documentId must be a uuid or a urlId slug
	res := requester.Post("/api/accessRequests.info", map[string]any{"documentId": "not a slug"}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "documentId: Must be a valid UUID or slug" {
		t.Fatalf("unexpected message: %v", res.JSON["message"])
	}

	// should return access request correctly by id, and by documentId
	request := f.request(t, f.openDoc, nil)
	if got := requester.Post("/api/accessRequests.info", map[string]any{"id": request.Id}).Expect(t, http.StatusOK).Data(); got["id"] != request.Id || got["status"] != "pending" {
		t.Fatalf("unexpected request %v", got)
	}
	if got := requester.Post("/api/accessRequests.info", map[string]any{"documentId": f.openDoc.GetString("urlId")}).Expect(t, http.StatusOK).Data(); got["id"] != request.Id {
		t.Fatalf("unexpected request %v", got)
	}

	// should return 404 if access request not found
	requester.Post("/api/accessRequests.info", map[string]any{"id": "00000000-0000-4000-8000-000000000000"}).Expect(t, http.StatusNotFound)
	f.as(t, f.owner).Post("/api/accessRequests.info", map[string]any{"documentId": f.openDoc.Id}).Expect(t, http.StatusNotFound)

	// Only the requester and admins read it.
	f.as(t, f.owner).Post("/api/accessRequests.info", map[string]any{"id": request.Id}).Expect(t, http.StatusForbidden)
	f.as(t, f.admin).Post("/api/accessRequests.info", map[string]any{"id": request.Id}).Expect(t, http.StatusOK)

	// A deleted responder is left out, as the paranoid User scope does.
	gone := testutil.User(t, f.app, f.team, "gone@acme.test", "admin")
	dismissed := f.request(t, f.managedDoc, map[string]any{"status": "dismissed", "responderId": gone.Id, "respondedAt": types.NowDateTime()})
	gone.Set("deletedAt", types.NowDateTime())
	if err := f.app.Save(gone); err != nil {
		t.Fatal(err)
	}
	data := f.as(t, f.admin).Post("/api/accessRequests.info", map[string]any{"id": dismissed.Id}).Expect(t, http.StatusOK).Data()
	if _, ok := data["responder"]; ok || data["responderId"] != gone.Id {
		t.Fatalf("expected the deleted responder left out, got %v", data)
	}
}

func TestAccessRequestsApprove(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)
	f.unauthenticated(t, "/api/accessRequests.approve")

	// should approve an access request and grant access
	request := f.request(t, f.openDoc, nil)
	data := admin.Post("/api/accessRequests.approve", map[string]any{"id": request.Id, "permission": "read_write"}).Expect(t, http.StatusOK).Data()
	if data["status"] != "approved" || data["responderId"] != f.admin.Id || data["respondedAt"] == nil || data["responder"].(map[string]any)["id"] != f.admin.Id {
		t.Fatalf("unexpected request %v", data)
	}
	if m := f.membership(t, f.openDoc, f.requester); m == nil || m.GetString("permission") != "read_write" {
		t.Fatalf("expected a read_write membership, got %v", m)
	}
	for _, name := range []string{"access_requests.update", "documents.add_user"} {
		if n, _ := f.app.CountRecords("events", dbx.HashExp{"name": name}); n != 1 {
			t.Fatalf("expected a %s event", name)
		}
	}

	// should not allow approving requests that have been responded to
	admin.Post("/api/accessRequests.approve", map[string]any{"id": request.Id}).Expect(t, http.StatusBadRequest)

	// should allow a document manager who is not a workspace admin to
	// approve, with read by default
	managed := f.request(t, f.managedDoc, nil)
	f.as(t, f.manager).Post("/api/accessRequests.approve", map[string]any{"id": managed.Id}).Expect(t, http.StatusOK)
	if m := f.membership(t, f.managedDoc, f.requester); m == nil || m.GetString("permission") != "read" {
		t.Fatalf("expected a read membership, got %v", m)
	}

	// should not allow non-managers to approve requests, nor reveal the
	// status of responded ones
	pending := f.request(t, f.privateDoc, nil)
	f.as(t, f.outsider).Post("/api/accessRequests.approve", map[string]any{"id": pending.Id, "permission": "read_write"}).Expect(t, http.StatusForbidden)
	f.as(t, f.manager).Post("/api/accessRequests.approve", map[string]any{"id": pending.Id}).Expect(t, http.StatusForbidden)
	f.as(t, f.outsider).Post("/api/accessRequests.approve", map[string]any{"id": request.Id}).Expect(t, http.StatusForbidden)
	admin.Post("/api/accessRequests.approve", map[string]any{"id": pending.Id, "permission": "owner"}).Expect(t, http.StatusBadRequest)
}

func TestAccessRequestsApproveKeepsMembership(t *testing.T) {
	f := setup(t)

	// should be a no-op when user already has membership
	testutil.Save(t, f.app, "user_permissions", map[string]any{
		"userId": f.requester.Id, "documentId": f.openDoc.Id, "createdById": f.admin.Id, "permission": "read",
	})
	request := f.request(t, f.openDoc, nil)
	f.as(t, f.admin).Post("/api/accessRequests.approve", map[string]any{"id": request.Id, "permission": "read_write"}).Expect(t, http.StatusOK)
	all, _ := f.app.FindAllRecords("user_permissions", dbx.HashExp{"documentId": f.openDoc.Id, "userId": f.requester.Id})
	if len(all) != 1 || all[0].GetString("permission") != "read" {
		t.Fatalf("expected the membership unchanged, got %v", all)
	}
}

func TestAccessRequestsDismiss(t *testing.T) {
	f := setup(t)
	f.unauthenticated(t, "/api/accessRequests.dismiss")

	// should dismiss an access request
	request := f.request(t, f.openDoc, nil)
	data := f.as(t, f.admin).Post("/api/accessRequests.dismiss", map[string]any{"id": request.Id}).Expect(t, http.StatusOK).Data()
	if data["status"] != "dismissed" || data["responderId"] != f.admin.Id || f.membership(t, f.openDoc, f.requester) != nil {
		t.Fatalf("unexpected request %v", data)
	}

	// should be a no-op when request has already been responded to
	other := testutil.User(t, f.app, f.team, "admin2@acme.test", "admin")
	data = f.as(t, other).Post("/api/accessRequests.dismiss", map[string]any{"id": request.Id}).Expect(t, http.StatusOK).Data()
	if data["status"] != "dismissed" || data["responderId"] != f.admin.Id {
		t.Fatalf("expected the first answer to stay, got %v", data)
	}

	// should allow a document manager who is not a workspace admin to
	// dismiss
	managed := f.request(t, f.managedDoc, nil)
	data = f.as(t, f.manager).Post("/api/accessRequests.dismiss", map[string]any{"id": managed.Id}).Expect(t, http.StatusOK).Data()
	if data["status"] != "dismissed" || data["responderId"] != f.manager.Id {
		t.Fatalf("unexpected request %v", data)
	}

	// should not allow non-managers to dismiss requests
	pending := f.request(t, f.privateDoc, nil)
	f.as(t, f.outsider).Post("/api/accessRequests.dismiss", map[string]any{"id": pending.Id}).Expect(t, http.StatusForbidden)
	f.as(t, f.manager).Post("/api/accessRequests.dismiss", map[string]any{"id": pending.Id}).Expect(t, http.StatusForbidden)
}
