package views_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/views"
)

type fixture struct {
	app     core.App
	handler http.Handler
	team    *core.Record
	user    *core.Record
	open    *core.Record
	doc     *core.Record
}

// setup mirrors views.test.ts: a user and a document of theirs.
func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	deps := service.Deps{}.WithDefaults(app)
	events.Register(app, deps.Events, views.Audited...)
	views.Register(app, deps)
	f := &fixture{app: app, team: testutil.Team(t, app, "Acme")}
	f.user = testutil.User(t, app, f.team, "user@acme.test", "member")
	f.open = testutil.Collection(t, app, f.user, "Open", "read_write")
	f.doc = testutil.Document(t, app, f.open, f.user, "Doc", nil)
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) as(t *testing.T, u *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, u)
}

func (f *fixture) view(t *testing.T, u, doc *core.Record) map[string]any {
	t.Helper()
	return f.as(t, u).Post("/api/views.create", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusOK).Data()
}

func TestViewsList(t *testing.T) {
	f := setup(t)
	f.view(t, f.user, f.doc)

	// should return views for a document
	res := f.as(t, f.user).Post("/api/views.list", map[string]any{"documentId": f.doc.Id}).Expect(t, http.StatusOK)
	data := res.List()
	if len(data) != 1 || data[0]["count"] != float64(1) || data[0]["user"].(map[string]any)["name"] != f.user.GetString("name") ||
		data[0]["firstViewedAt"] == nil || data[0]["lastViewedAt"] == nil {
		t.Fatalf("unexpected views %v", data)
	}

	// should default to a limit of 100
	if limit := res.JSON["pagination"].(map[string]any)["limit"]; limit != float64(100) {
		t.Fatalf("expected limit 100, got %v", limit)
	}
}

func TestViewsListPaginates(t *testing.T) {
	f := setup(t)
	for _, email := range []string{"a@acme.test", "b@acme.test", "c@acme.test"} {
		f.view(t, testutil.User(t, f.app, f.team, email, "member"), f.doc)
	}
	user := f.as(t, f.user)
	first := user.Post("/api/views.list", map[string]any{"documentId": f.doc.Id, "limit": 2}).Expect(t, http.StatusOK).List()
	next := user.Post("/api/views.list", map[string]any{"documentId": f.doc.Id, "limit": 2, "offset": 2}).Expect(t, http.StatusOK).List()
	if len(first) != 2 || len(next) != 1 {
		t.Fatalf("expected pages of 2 and 1, got %d and %d", len(first), len(next))
	}
	ids := map[any]bool{}
	for _, v := range append(first, next...) {
		ids[v["id"]] = true
	}
	if len(ids) != 3 {
		t.Fatalf("expected 3 distinct views, got %v", ids)
	}
}

func TestViewsListSuspendedUsers(t *testing.T) {
	f := setup(t)
	suspended := testutil.User(t, f.app, f.team, "gone@acme.test", "member")
	f.view(t, suspended, f.doc)
	suspended.Set("suspendedAt", types.NowDateTime())
	if err := f.app.Save(suspended); err != nil {
		t.Fatal(err)
	}

	// should not return views for suspended user by default
	user := f.as(t, f.user)
	if data := user.Post("/api/views.list", map[string]any{"documentId": f.doc.Id}).Expect(t, http.StatusOK).List(); len(data) != 0 {
		t.Fatalf("expected no views, got %v", data)
	}
	if data := user.Post("/api/views.list", map[string]any{"documentId": f.doc.Id, "includeSuspended": true}).Expect(t, http.StatusOK).List(); len(data) != 1 {
		t.Fatalf("expected the suspended user's view, got %v", data)
	}
}

func TestViewsReadOnlyCollection(t *testing.T) {
	f := setup(t)
	admin := testutil.User(t, f.app, f.team, "admin@acme.test", "admin")
	c := testutil.Collection(t, f.app, admin, "Private", "")
	doc := testutil.Document(t, f.app, c, admin, "Read only", nil)
	testutil.Save(t, f.app, "user_permissions", map[string]any{
		"userId": f.user.Id, "outlineCollectionId": c.Id, "permission": "read", "createdById": admin.Id,
	})

	// should allow creating a view record for document in read-only collection
	if v := f.view(t, f.user, doc); v["count"] != float64(1) {
		t.Fatalf("unexpected view %v", v)
	}

	// should return views for a document in read-only collection
	data := f.as(t, f.user).Post("/api/views.list", map[string]any{"documentId": doc.Id}).Expect(t, http.StatusOK).List()
	if len(data) != 1 || data[0]["user"].(map[string]any)["name"] != f.user.GetString("name") {
		t.Fatalf("unexpected views %v", data)
	}
}

func TestViewsInsightsDisabled(t *testing.T) {
	f := setup(t)
	doc := testutil.Document(t, f.app, f.open, f.user, "Private insights", map[string]any{"insightsEnabled": false})
	f.as(t, f.user).Post("/api/views.list", map[string]any{"documentId": doc.Id}).ExpectError(t, http.StatusBadRequest, "Insights are not enabled for this document")
}

func TestViewsCreate(t *testing.T) {
	f := setup(t)

	// should allow creating a view record for document
	first := f.view(t, f.user, f.doc)
	if first["count"] != float64(1) || first["userId"] != f.user.Id || first["documentId"] != f.doc.Id {
		t.Fatalf("unexpected view %v", first)
	}

	// A second view counts on the same record, and both write views.create.
	second := f.view(t, f.user, f.doc)
	if second["id"] != first["id"] || second["count"] != float64(2) {
		t.Fatalf("expected the view counted again, got %v", second)
	}
	where := dbx.HashExp{"name": "views.create", "modelId": first["id"], "documentId": f.doc.Id, "userId": f.user.Id, "actorId": f.user.Id}
	if n := testutil.Count(t, f.app, "events", where); n != 2 {
		t.Fatalf("expected 2 views.create events, got %d", n)
	}

	// The count is @SkipChangeset, so the first view's changes leave it out.
	var changes []*core.Record
	if err := f.app.RecordQuery("events").AndWhere(where).AndWhere(dbx.NewExp("[[changes]] != '' AND [[changes]] != 'null'")).All(&changes); err != nil {
		t.Fatal(err)
	}
	for _, ev := range changes {
		var c events.Changes
		if err := ev.UnmarshalJSONField("changes", &c); err != nil {
			t.Fatal(err)
		}
		if _, ok := c.Attributes["count"]; ok {
			t.Fatalf("expected count left out of the changes, got %v", c.Attributes)
		}
	}
}

func TestViewsAuth(t *testing.T) {
	f := setup(t)
	anon := testutil.Anonymous(t, f.handler)
	outsider := f.as(t, testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "out@other.test", "member"))
	for _, path := range []string{"/api/views.list", "/api/views.create"} {
		// should require authentication
		anon.Post(path, map[string]any{"documentId": f.doc.Id}).Expect(t, http.StatusUnauthorized)

		// should require authorization
		outsider.Post(path, map[string]any{"documentId": f.doc.Id}).Expect(t, http.StatusForbidden)
		f.as(t, f.user).Post(path, map[string]any{"documentId": "nope"}).Expect(t, http.StatusBadRequest)
	}
	if testutil.Count(t, f.app, "views") != 0 {
		t.Fatal("expected no views")
	}
}

func TestViewsCreateRefusesAPIKeys(t *testing.T) {
	f := setup(t)
	secret := strings.Repeat("a", 38) // a legacy key, stored as is
	testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": f.user.Id, "secret": secret})
	client := testutil.Anonymous(t, f.handler)
	client.Header.Set("Authorization", "Bearer "+secret)
	client.Post("/api/views.list", map[string]any{"documentId": f.doc.Id}).Expect(t, http.StatusOK)
	client.Post("/api/views.create", map[string]any{"documentId": f.doc.Id}).ExpectError(t, http.StatusForbidden, "Invalid authentication type")
}

// Ports server/models/View.test.ts through the views.* endpoints:
// findByDocument is views.list and incrementOrCreate is views.create. The
// cases share an app, each with documents of its own.
func TestView(t *testing.T) {
	f := setup(t)
	n := 0
	doc := func(t *testing.T) *core.Record {
		n++
		return testutil.Document(t, f.app, f.open, f.user, fmt.Sprintf("Doc %d", n), nil)
	}
	user := func(t *testing.T) *core.Record {
		return testutil.User(t, f.app, f.team, uuid.NewString()+"@acme.test", "member")
	}

	t.Run("findByDocument", func(t *testing.T) {
		list := func(t *testing.T, d *core.Record) []map[string]any {
			t.Helper()
			return f.as(t, f.user).Post("/api/views.list", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK).List()
		}
		t.Run("should return list of views", func(t *testing.T) {
			d := doc(t)
			f.view(t, f.user, d)
			if views := list(t, d); len(views) != 1 || views[0]["user"].(map[string]any)["id"] != f.user.Id {
				t.Fatalf("unexpected views %v", views)
			}
		})
		t.Run("should not return views for deleted users", func(t *testing.T) {
			d, viewer := doc(t), user(t)
			f.view(t, viewer, d)
			testutil.Set(t, f.app, viewer, "deletedAt", types.NowDateTime())
			if views := list(t, d); len(views) != 0 {
				t.Fatalf("expected no views, got %v", views)
			}
		})
	})

	t.Run("incrementOrCreate", func(t *testing.T) {
		t.Run("should create a new view when one doesn't exist", func(t *testing.T) {
			d := doc(t)
			if v := f.view(t, f.user, d); v["documentId"] != d.Id || v["userId"] != f.user.Id || v["count"] != float64(1) {
				t.Fatalf("unexpected view %v", v)
			}
		})
		t.Run("should increment count when view already exists", func(t *testing.T) {
			d := doc(t)
			first := f.view(t, f.user, d)
			if second := f.view(t, f.user, d); second["count"] != float64(2) || second["id"] != first["id"] {
				t.Fatalf("first %v, second %v", first, second)
			}
		})
		t.Run("should create separate views for different users", func(t *testing.T) {
			d, other := doc(t), user(t)
			v1, v2 := f.view(t, f.user, d), f.view(t, other, d)
			if v1["id"] == v2["id"] || v1["userId"] != f.user.Id || v2["userId"] != other.Id || v1["count"] != float64(1) || v2["count"] != float64(1) {
				t.Fatalf("v1 %v, v2 %v", v1, v2)
			}
		})
		t.Run("should create separate views for different documents", func(t *testing.T) {
			d1, d2 := doc(t), doc(t)
			v1, v2 := f.view(t, f.user, d1), f.view(t, f.user, d2)
			if v1["id"] == v2["id"] || v1["documentId"] != d1.Id || v2["documentId"] != d2.Id || v1["count"] != float64(1) || v2["count"] != float64(1) {
				t.Fatalf("v1 %v, v2 %v", v1, v2)
			}
		})
		t.Run("should update lastViewedAt on increment", func(t *testing.T) {
			d := doc(t)
			first := f.view(t, f.user, d)

			// Move the first view a second into the past, as Node fakes the clock.
			earlier := types.NowDateTime().Add(-time.Second)
			if _, err := f.app.DB().Update("views", dbx.Params{"updatedAt": earlier.String()}, dbx.HashExp{"id": first["id"]}).Execute(); err != nil {
				t.Fatal(err)
			}
			second := f.view(t, f.user, d)
			after, err := types.ParseDateTime(second["lastViewedAt"])
			if err != nil || !after.After(earlier) {
				t.Fatalf("lastViewedAt %v not after %v (%v)", second["lastViewedAt"], earlier, err)
			}
		})
	})
}
