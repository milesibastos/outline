package activity_test

import (
	"net/http"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/activity"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app         core.App
	handler     http.Handler
	team        *core.Record
	user, admin *core.Record
	collection  *core.Record
	doc         *core.Record
}

// setup mirrors events.test.ts: a member and an admin, and a document of
// the member's in an open collection.
func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	deps := service.Deps{}.WithDefaults(app)
	collections.Register(app, deps)
	activity.Register(app, deps)
	f := &fixture{app: app, handler: testutil.Handler(t, app), team: testutil.Team(t, app, "Acme")}
	f.user = testutil.User(t, app, f.team, "user@acme.test", "member")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.collection = testutil.Collection(t, app, f.user, "Open", "read_write")
	f.doc = testutil.Document(t, app, f.collection, f.user, "Doc", nil)
	return f
}

func (f *fixture) as(t *testing.T, u *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, u)
}

// event is buildEvent: an event of the team by actor about the document
// (none when doc is nil).
func (f *fixture) event(t *testing.T, name string, actor, doc *core.Record, extra map[string]any) *core.Record {
	data := map[string]any{"name": name, "teamId": f.team.Id, "actorId": actor.Id}
	if doc != nil {
		data["documentId"] = doc.Id
		data["outlineCollectionId"] = doc.GetString("outlineCollectionId")
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "events", data)
}

// list returns the ids of the events the user lists with body.
func (f *fixture) list(t *testing.T, u *core.Record, body map[string]any) []string {
	t.Helper()
	var ids []string
	for _, ev := range f.as(t, u).Post("/api/events.list", body).Expect(t, http.StatusOK).List() {
		ids = append(ids, ev["id"].(string))
	}
	return ids
}

func TestEventsListActivity(t *testing.T) {
	f := setup(t)
	f.event(t, "users.promote", f.admin, nil, map[string]any{"userId": f.user.Id})
	publish := f.event(t, "documents.publish", f.admin, f.doc, map[string]any{
		"ip": "10.0.0.1", "changes": map[string]any{"attributes": map[string]any{"title": "Doc"}},
	})

	// should only return activity events
	res := f.as(t, f.user).Post("/api/events.list", map[string]any{"collectionId": f.collection.Id}).Expect(t, http.StatusOK)
	data := res.List()
	if len(data) != 1 || data[0]["id"] != publish.Id {
		t.Fatalf("unexpected events %v", data)
	}

	// The actor's IP and the changes are for the audit log only.
	ev := data[0]
	if _, ok := ev["actorIpAddress"]; ok || ev["changes"] != nil || ev["actor"].(map[string]any)["id"] != f.admin.Id ||
		ev["documentId"] != f.doc.Id || ev["collectionId"] != f.collection.Id {
		t.Fatalf("unexpected event %v", ev)
	}

	// should allow non-admins to list events when collectionId is specified,
	// and filtering by documentId
	if got := f.list(t, f.user, map[string]any{"documentId": f.doc.Id}); !slices.Equal(got, []string{publish.Id}) {
		t.Fatalf("unexpected events %v", got)
	}
}

func TestEventsListAuditLog(t *testing.T) {
	f := setup(t)

	// should require the audit log entitlement: self-hosted teams are on
	// the Community plan, which has no audit log
	f.as(t, f.admin).Post("/api/events.list", map[string]any{"auditLog": true}).Expect(t, http.StatusForbidden)

	// should require authorization for audit events
	f.as(t, f.user).Post("/api/events.list", map[string]any{"auditLog": true}).Expect(t, http.StatusForbidden)

	// should require authentication
	testutil.Anonymous(t, f.handler).Post("/api/events.list", nil).Expect(t, http.StatusUnauthorized)
}

func TestEventsListFilters(t *testing.T) {
	f := setup(t)
	f.event(t, "users.promote", f.admin, nil, map[string]any{"userId": f.user.Id})
	byAdmin := f.event(t, "documents.archive", f.admin, f.doc, nil)
	byUser := f.event(t, "documents.publish", f.user, f.doc, nil)

	// should not allow members to filter by actorId
	f.as(t, f.user).Post("/api/events.list", map[string]any{"actorId": f.admin.Id, "collectionId": f.collection.Id}).Expect(t, http.StatusForbidden)

	// should allow filtering by actorId when it's the current user
	if got := f.list(t, f.user, map[string]any{"actorId": f.user.Id, "collectionId": f.collection.Id}); !slices.Equal(got, []string{byUser.Id}) {
		t.Fatalf("unexpected events by the user %v", got)
	}
	if got := f.list(t, f.admin, map[string]any{"actorId": f.admin.Id}); !slices.Equal(got, []string{byAdmin.Id}) {
		t.Fatalf("unexpected events by the admin %v", got)
	}

	// should allow filtering by actorId: an admin reads the details of
	// another user of the team
	if got := f.list(t, f.admin, map[string]any{"actorId": f.user.Id}); !slices.Equal(got, []string{byUser.Id}) {
		t.Fatalf("unexpected events by the member %v", got)
	}
	f.as(t, f.admin).Post("/api/events.list", map[string]any{"actorId": "00000000-0000-4000-8000-000000000000"}).Expect(t, http.StatusForbidden)

	// should allow filtering by event name, and by the events param
	if got := f.list(t, f.admin, map[string]any{"name": "documents.publish"}); !slices.Equal(got, []string{byUser.Id}) {
		t.Fatalf("unexpected events by name %v", got)
	}
	if got := f.list(t, f.admin, map[string]any{"events": []string{"documents.publish"}}); !slices.Equal(got, []string{byUser.Id}) {
		t.Fatalf("unexpected events by events %v", got)
	}

	// An audit-only name is not in the activity stream.
	if got := f.list(t, f.admin, map[string]any{"events": []string{"users.promote"}}); len(got) != 0 {
		t.Fatalf("expected no audit events, got %v", got)
	}
	f.as(t, f.admin).Post("/api/events.list", map[string]any{"events": []string{"nope"}}).Expect(t, http.StatusBadRequest)
	f.as(t, f.admin).Post("/api/events.list", map[string]any{"sort": "actorId"}).Expect(t, http.StatusBadRequest)

	// Sorted by name, ascending.
	if got := f.list(t, f.admin, map[string]any{"sort": "name", "direction": "ASC"}); !slices.Equal(got, []string{byAdmin.Id, byUser.Id}) {
		t.Fatalf("unexpected order %v", got)
	}
}

func TestEventsListAccess(t *testing.T) {
	f := setup(t)
	other := testutil.User(t, f.app, f.team, "other@acme.test", "member")

	// should not return events for documentId without authorization
	outsider := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "out@other.test", "member")
	f.as(t, outsider).Post("/api/events.list", map[string]any{"documentId": f.doc.Id}).Expect(t, http.StatusForbidden)

	// should not return events for private drafts created by other users
	draft := testutil.Document(t, f.app, nil, f.user, "Draft", map[string]any{"publishedAt": ""})
	deleted := f.event(t, "documents.delete", f.user, draft, nil)
	f.as(t, other).Post("/api/events.list", nil).Expect(t, http.StatusForbidden)
	f.as(t, other).Post("/api/events.list", map[string]any{"documentId": draft.Id}).Expect(t, http.StatusForbidden)

	// should return events without collection for admins
	if got := f.list(t, f.admin, nil); !slices.Contains(got, deleted.Id) {
		t.Fatalf("expected the draft's event, got %v", got)
	}
}

func TestEventsListDeletedActor(t *testing.T) {
	f := setup(t)
	ev := f.event(t, "documents.publish", f.user, f.doc, nil)
	testutil.Set(t, f.app, f.user, "deletedAt", types.NowDateTime())

	// should return events with deleted actors
	data := f.as(t, f.admin).Post("/api/events.list", nil).Expect(t, http.StatusOK).List()
	if len(data) != 1 || data[0]["id"] != ev.Id || data[0]["actor"].(map[string]any)["id"] != f.user.Id {
		t.Fatalf("unexpected events %v", data)
	}

	// User.findByPk leaves deleted users out, so filtering by one is not
	// authorized.
	f.as(t, f.admin).Post("/api/events.list", map[string]any{"actorId": f.user.Id}).Expect(t, http.StatusForbidden)
}
