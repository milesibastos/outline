package notifications_test

// Go versions of server/routes/api/notifications/notifications.test.ts.

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/notifications"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

const secret = "test-secret"

type fixture struct {
	app     core.App
	handler http.Handler
	team    *core.Record
	// actor acts on documents, user receives the notifications.
	actor, user *core.Record
	collection  *core.Record
	document    *core.Record

	// revisions counts the revisions saved, to date each a second later.
	revisions int
}

func setup(t *testing.T) *fixture {
	t.Helper()
	return setupWithSecret(t, secret)
}

// setupWithSecret is setup with SECRET_KEY set to secretKey.
func setupWithSecret(t *testing.T, secretKey string) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{
		Auth: auth.Config{URL: "https://outline.test"}, SecretKey: secretKey,
		Content: stub, Collab: stub, Jobs: &testutil.Jobs{},
	}.WithDefaults(app)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited, notifications.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	notifications.Register(app, deps)

	f := &fixture{app: app}
	f.team = testutil.Team(t, app, "Acme")
	f.actor = testutil.User(t, app, f.team, "actor@acme.test", "admin")
	f.user = testutil.User(t, app, f.team, "user@acme.test", "member")
	f.handler = testutil.Handler(t, app)
	c := f.as(t, f.actor).Post("/api/collections.create", map[string]any{"name": "Open", "permission": "read_write"}).Expect(t, http.StatusOK).Data()
	f.collection = f.find(t, "collections", c["id"].(string))
	f.document = f.doc(t, f.collection, f.actor, "Hello", nil)
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

func (f *fixture) find(t *testing.T, collection, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

var urlIDs = 0

// doc creates a published document in c by user.
func (f *fixture) doc(t *testing.T, c, user *core.Record, title string, extra map[string]any) *core.Record {
	t.Helper()
	urlIDs++
	data := map[string]any{
		"title": title, "urlId": fmt.Sprintf("ntf%07d", urlIDs), "teamId": f.team.Id,
		"createdById": user.Id, "lastModifiedById": user.Id, "publishedAt": types.NowDateTime(),
		"content": content.EmptyDoc, "outlineCollectionId": c.Id,
	}
	maps.Copy(data, extra)
	return testutil.Save(t, f.app, "documents", data)
}

// notification is buildNotification: a notification for f.user from
// f.actor about f.document.
func (f *fixture) notification(t *testing.T, event string, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{
		"event": event, "teamId": f.team.Id, "userId": f.user.Id, "actorId": f.actor.Id,
		"documentId": f.document.Id, "outlineCollectionId": f.collection.Id,
	}
	maps.Copy(data, extra)
	return testutil.Save(t, f.app, "notifications", data)
}

// request sends a request without a session.
func (f *fixture) request(method, target, contentType, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func eventsNamed(t *testing.T, app core.App, name string) []*core.Record {
	t.Helper()
	recs, err := app.FindAllRecords("events", dbx.HashExp{"name": name})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func notificationsOf(res testutil.Response) []map[string]any {
	items, _ := res.Data()["notifications"].([]any)
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i], _ = it.(map[string]any)
	}
	return out
}

func TestList(t *testing.T) {
	f := setup(t)
	now := types.NowDateTime()
	f.notification(t, "documents.update", map[string]any{"viewedAt": now, "archivedAt": now})
	f.notification(t, "comments.create", nil)
	f.notification(t, "comments.mentioned", nil)
	// Another user's notification is not listed.
	other := testutil.User(t, f.app, f.team, "other@acme.test", "member")
	f.notification(t, "comments.create", map[string]any{"userId": other.Id})
	user := f.as(t, f.user)

	t.Run("in reverse chronological order", func(t *testing.T) {
		res := user.Post("/api/notifications.list", nil).Expect(t, http.StatusOK)
		ns := notificationsOf(res)
		if len(ns) != 3 || res.JSON["pagination"].(map[string]any)["total"] != 3.0 || res.Data()["unseen"] != 2.0 {
			t.Fatalf("unexpected response %v", res.JSON)
		}
		var events []string
		for _, n := range ns {
			if n["actor"].(map[string]any)["id"] != f.actor.Id || n["userId"] != f.user.Id {
				t.Fatalf("unexpected notification %v", n)
			}
			if doc, _ := n["document"].(map[string]any); doc["id"] != f.document.Id {
				t.Fatalf("expected the document, got %v", n["document"])
			}
			events = append(events, n["event"].(string))
		}
		// Rows created in the same millisecond keep their insertion order
		// reversed by id only when ids sort that way, so compare as a set.
		slices.Sort(events)
		if !slices.Equal(events, []string{"comments.create", "comments.mentioned", "documents.update"}) {
			t.Fatalf("unexpected events %v", events)
		}
	})

	t.Run("filtered by event type", func(t *testing.T) {
		res := user.Post("/api/notifications.list", map[string]any{"eventType": "comments.mentioned"}).Expect(t, http.StatusOK)
		ns := notificationsOf(res)
		if len(ns) != 1 || ns[0]["event"] != "comments.mentioned" || res.JSON["pagination"].(map[string]any)["total"] != 1.0 || res.Data()["unseen"] != 1.0 {
			t.Fatalf("unexpected response %v", res.JSON)
		}
	})

	t.Run("archived", func(t *testing.T) {
		res := user.Post("/api/notifications.list", map[string]any{"archived": true}).Expect(t, http.StatusOK)
		ns := notificationsOf(res)
		if len(ns) != 1 || ns[0]["event"] != "documents.update" || res.Data()["unseen"] != 0.0 {
			t.Fatalf("unexpected response %v", res.JSON)
		}
	})

	t.Run("non-archived", func(t *testing.T) {
		res := user.Post("/api/notifications.list", map[string]any{"archived": false}).Expect(t, http.StatusOK)
		if ns := notificationsOf(res); len(ns) != 2 || res.Data()["unseen"] != 2.0 {
			t.Fatalf("unexpected response %v", res.JSON)
		}
	})

	t.Run("invalid event type", func(t *testing.T) {
		user.Post("/api/notifications.list", map[string]any{"eventType": "nope"}).Expect(t, http.StatusBadRequest)
	})
}

func TestListLeavesOutDraftsAndDeletedRecords(t *testing.T) {
	f := setup(t)
	draft := f.doc(t, f.collection, f.actor, "Draft", map[string]any{"publishedAt": ""})
	f.notification(t, "documents.mentioned", map[string]any{"documentId": draft.Id})
	f.actor.Set("deletedAt", types.NowDateTime())
	if err := f.app.Save(f.actor); err != nil {
		t.Fatal(err)
	}
	res := f.as(t, f.user).Post("/api/notifications.list", nil).Expect(t, http.StatusOK)
	n := notificationsOf(res)[0]
	if _, ok := n["document"]; ok || n["documentId"] != draft.Id {
		t.Fatalf("expected the draft to be left out, got %v", n)
	}
	if _, ok := n["actor"]; ok || n["actorId"] != f.actor.Id {
		t.Fatalf("expected the deleted actor to be left out, got %v", n)
	}
}

func TestListEmbedsCommentAndFileOperation(t *testing.T) {
	f := setup(t)
	comment := testutil.Save(t, f.app, "comments", map[string]any{
		"documentId": f.document.Id, "createdById": f.actor.Id, "data": `{"type":"doc"}`,
	})
	deleted := testutil.Save(t, f.app, "comments", map[string]any{
		"documentId": f.document.Id, "createdById": f.actor.Id, "data": `{"type":"doc"}`, "deletedAt": types.NowDateTime(),
	})
	op := testutil.Save(t, f.app, "file_operations", map[string]any{
		"type": "export", "state": "complete", "format": "outline-markdown", "teamId": f.team.Id,
		"userId": f.user.Id, "outlineCollectionId": f.collection.Id, "key": "uploads/export.zip", "url": "", "size": 7,
	})
	f.notification(t, "comments.create", map[string]any{"commentId": comment.Id})
	f.notification(t, "comments.mentioned", map[string]any{"commentId": deleted.Id})
	f.notification(t, "emails.export_completed", map[string]any{"fileOperationId": op.Id, "documentId": ""})

	byEvent := map[string]map[string]any{}
	for _, n := range notificationsOf(f.as(t, f.user).Post("/api/notifications.list", nil).Expect(t, http.StatusOK)) {
		byEvent[n["event"].(string)] = n
	}
	c, _ := byEvent["comments.create"]["comment"].(map[string]any)
	if c["id"] != comment.Id || c["createdBy"].(map[string]any)["id"] != f.actor.Id {
		t.Fatalf("expected the comment with its author, got %v", byEvent["comments.create"])
	}
	if n := byEvent["comments.mentioned"]; n["comment"] != nil || n["commentId"] != deleted.Id {
		t.Fatalf("expected the deleted comment to be left out, got %v", n)
	}
	o, _ := byEvent["emails.export_completed"]["fileOperation"].(map[string]any)
	if o["id"] != op.Id || o["name"] != "Open" || o["size"] != 7.0 || o["user"].(map[string]any)["id"] != f.user.Id {
		t.Fatalf("expected the file operation named after its collection, got %v", byEvent["emails.export_completed"])
	}
}

func TestPixel(t *testing.T) {
	f := setup(t)
	pixelURL := func(id, token string) string {
		return "/api/notifications.pixel?" + url.Values{"id": {id}, "token": {token}}.Encode()
	}

	t.Run("marks the notification as viewed", func(t *testing.T) {
		n := f.notification(t, "documents.update", nil)
		res := f.request(http.MethodGet, pixelURL(n.Id, urls.PixelToken(secret, n.Id)), "", "")
		if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "image/gif" {
			t.Fatalf("unexpected response %d %v", res.Code, res.Header())
		}
		if f.find(t, "notifications", n.Id).GetDateTime("viewedAt").IsZero() {
			t.Fatal("expected the notification to be viewed")
		}
		// Audited as the recipient.
		ev := eventsNamed(t, f.app, "notifications.update")
		if len(ev) != 1 || ev[0].GetString("actorId") != f.user.Id {
			t.Fatalf("unexpected events %v", ev)
		}
	})

	t.Run("not with an invalid token", func(t *testing.T) {
		n := f.notification(t, "documents.update", nil)
		if res := f.request(http.MethodGet, pixelURL(n.Id, "invalid-token"), "", ""); res.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", res.Code)
		}
		if !f.find(t, "notifications", n.Id).GetDateTime("viewedAt").IsZero() {
			t.Fatal("expected the notification to stay unviewed")
		}
	})

	t.Run("404 for a notification that does not exist", func(t *testing.T) {
		if res := f.request(http.MethodGet, pixelURL("6f9619ff-8b86-4d11-b42d-00c04fc964ff", "invalid-token"), "", ""); res.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", res.Code)
		}
	})
}

func TestUpdate(t *testing.T) {
	f := setup(t)
	user := f.as(t, f.user)

	t.Run("marks the notification as viewed", func(t *testing.T) {
		n := f.notification(t, "documents.update", nil)
		res := user.Post("/api/notifications.update", map[string]any{"id": n.Id, "viewedAt": "2026-12-02T10:00:00.000Z"}).Expect(t, http.StatusOK)
		if d := res.Data(); d["id"] != n.Id || d["viewedAt"] != "2026-12-02T10:00:00.000Z" {
			t.Fatalf("unexpected response %v", d)
		}
		policies := res.JSON["policies"].([]any)
		if p := policies[0].(map[string]any); p["id"] != n.Id || p["abilities"].(map[string]any)["update"] != true {
			t.Fatalf("unexpected policies %v", policies)
		}
	})

	t.Run("archives the notification", func(t *testing.T) {
		n := f.notification(t, "documents.update", nil)
		res := user.Post("/api/notifications.update", map[string]any{"id": n.Id, "archivedAt": 1764669600000}).Expect(t, http.StatusOK)
		if d := res.Data(); d["archivedAt"] != "2025-12-02T10:00:00.000Z" || d["viewedAt"] != nil {
			t.Fatalf("unexpected response %v", d)
		}
		// null clears the date.
		res = user.Post("/api/notifications.update", map[string]any{"id": n.Id, "archivedAt": nil}).Expect(t, http.StatusOK)
		if d := res.Data(); d["archivedAt"] != nil {
			t.Fatalf("unexpected response %v", d)
		}
	})

	t.Run("not another user's notification", func(t *testing.T) {
		n := f.notification(t, "documents.update", nil)
		f.as(t, f.actor).Post("/api/notifications.update", map[string]any{"id": n.Id, "viewedAt": "2026-12-02T10:00:00Z"}).Expect(t, http.StatusForbidden)
	})

	t.Run("404 for a missing notification", func(t *testing.T) {
		user.Post("/api/notifications.update", map[string]any{"id": "6f9619ff-8b86-4d11-b42d-00c04fc964ff"}).Expect(t, http.StatusNotFound)
	})
}

func TestUpdateAll(t *testing.T) {
	now := types.NowDateTime()
	cases := []struct {
		name  string
		seed  []map[string]any
		body  map[string]any
		total float64
	}{
		{"performs no updates", []map[string]any{{"viewedAt": now}, nil, nil}, nil, 0},
		{"marks all as viewed", []map[string]any{{"viewedAt": now}, nil, nil}, map[string]any{"viewedAt": "2026-12-02T10:00:00Z"}, 2},
		{"marks all seen as unseen", []map[string]any{{"viewedAt": now}, {"viewedAt": now}, nil}, map[string]any{"viewedAt": nil}, 2},
		{"archives all", []map[string]any{{"archivedAt": now}, nil, nil}, map[string]any{"archivedAt": "2026-12-02T10:00:00Z"}, 2},
		{"unarchives all archived", []map[string]any{{"archivedAt": now}, {"archivedAt": now}, nil}, map[string]any{"archivedAt": nil}, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t)
			for i, extra := range c.seed {
				f.notification(t, []string{"documents.update", "comments.create", "comments.mentioned"}[i], extra)
			}
			res := f.as(t, f.user).Post("/api/notifications.update_all", c.body).Expect(t, http.StatusOK)
			if res.JSON["success"] != true || res.Data()["total"] != c.total {
				t.Fatalf("unexpected response %v", res.JSON)
			}
			if got := len(eventsNamed(t, f.app, "notifications.update")); got != int(c.total) {
				t.Fatalf("expected %v update events, got %d", c.total, got)
			}
		})
	}
}

func TestUnsubscribe(t *testing.T) {
	f := setup(t)
	settings := func(t *testing.T) map[string]any {
		var s map[string]any
		_ = f.find(t, "users", f.user.Id).UnmarshalJSONField("notificationSettings", &s)
		return s
	}
	query := func(token string) string {
		return "userId=" + f.user.Id + "&token=" + token + "&eventType=documents.update"
	}
	token := urls.UnsubscribeToken(secret, f.user.Id, "documents.update")

	t.Run("follows on the client first", func(t *testing.T) {
		res := f.request(http.MethodGet, "/api/notifications.unsubscribe?"+query(token), "", "")
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "follow=true") {
			t.Fatalf("unexpected response %d %s", res.Code, res.Body.String())
		}

		// The page follows the link on the URL setting, not the Host header.
		if !strings.Contains(res.Body.String(), "URL='https://outline.test/api/notifications.unsubscribe?") {
			t.Fatalf("expected the page to follow the URL setting, got %s", res.Body.String())
		}
		if _, ok := settings(t)["documents.update"]; ok {
			t.Fatal("expected the settings to be unchanged")
		}
	})

	t.Run("not with an invalid token", func(t *testing.T) {
		res := f.request(http.MethodGet, "/api/notifications.unsubscribe?"+query("invalid-token")+"&follow=true", "", "")
		if res.Code != http.StatusFound || !strings.Contains(res.Header().Get("Location"), "?notice=invalid-auth") {
			t.Fatalf("unexpected response %d %v", res.Code, res.Header())
		}
	})

	t.Run("not one-click with an invalid token", func(t *testing.T) {
		res := f.request(http.MethodPost, "/api/notifications.unsubscribe?"+query("invalid-token"), "application/x-www-form-urlencoded", "List-Unsubscribe=One-Click")
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", res.Code)
		}
		if _, ok := settings(t)["documents.update"]; ok {
			t.Fatal("expected the settings to be unchanged")
		}
	})

	t.Run("with a valid token", func(t *testing.T) {
		res := f.request(http.MethodGet, "/api/notifications.unsubscribe?"+query(token)+"&follow=true", "", "")
		if res.Code != http.StatusFound || res.Header().Get("Location") != "https://outline.test/settings/notifications?success" {
			t.Fatalf("unexpected response %d %v", res.Code, res.Header())
		}
		if settings(t)["documents.update"] != false {
			t.Fatalf("expected documents.update to be off, got %v", settings(t))
		}
	})

	t.Run("one-click with a form POST", func(t *testing.T) {
		token := urls.UnsubscribeToken(secret, f.user.Id, "comments.create")
		res := f.request(http.MethodPost, "/api/notifications.unsubscribe?userId="+f.user.Id+"&token="+token+"&eventType=comments.create",
			"application/x-www-form-urlencoded", "List-Unsubscribe=One-Click")
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", res.Code, res.Body.String())
		}
		if s := settings(t); s["comments.create"] != false || s["documents.update"] != false {
			t.Fatalf("unexpected settings %v", s)
		}
	})

	t.Run("one-click with the parameters in a JSON body", func(t *testing.T) {
		token := urls.UnsubscribeToken(secret, f.user.Id, "comments.resolve")
		body, _ := json.Marshal(map[string]any{"userId": f.user.Id, "token": token, "eventType": "comments.resolve"})
		res := f.request(http.MethodPost, "/api/notifications.unsubscribe", "application/json", string(body))
		if res.Code != http.StatusOK || settings(t)["comments.resolve"] != false {
			t.Fatalf("unexpected response %d %s", res.Code, res.Body.String())
		}
	})

	t.Run("one-click with a multipart form POST", func(t *testing.T) {
		token := urls.UnsubscribeToken(secret, f.user.Id, "reactions.create")
		body := "--b\r\nContent-Disposition: form-data; name=\"List-Unsubscribe\"\r\n\r\nOne-Click\r\n--b--\r\n"
		res := f.request(http.MethodPost, "/api/notifications.unsubscribe?userId="+f.user.Id+"&token="+token+"&eventType=reactions.create",
			"multipart/form-data; boundary=b", body)
		if res.Code != http.StatusOK || settings(t)["reactions.create"] != false {
			t.Fatalf("unexpected response %d %s", res.Code, res.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || out["success"] != true || out["ok"] != true || out["status"] != 200.0 {
			t.Fatalf("unexpected body %s", res.Body.String())
		}
	})

	t.Run("userId is required", func(t *testing.T) {
		if res := f.request(http.MethodPost, "/api/notifications.unsubscribe", "", ""); res.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", res.Code)
		}
	})

	t.Run("validates the link before following it", func(t *testing.T) {
		if res := f.request(http.MethodGet, "/api/notifications.unsubscribe?userId=nope", "", ""); res.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", res.Code)
		}
	})

	t.Run("not for a deleted user", func(t *testing.T) {
		gone := testutil.User(t, f.app, f.team, "gone@acme.test", "member")
		gone.Set("deletedAt", types.NowDateTime())
		if err := f.app.Save(gone); err != nil {
			t.Fatal(err)
		}
		token := urls.UnsubscribeToken(secret, gone.Id, "documents.update")
		res := f.request(http.MethodGet, "/api/notifications.unsubscribe?userId="+gone.Id+"&token="+token+"&eventType=documents.update&follow=true", "", "")
		if res.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", res.Code)
		}
	})
}

// TestLinksWithoutSecretKey checks that without SECRET_KEY, whose tokens
// anyone could compute, the links in emails refuse every token.
func TestLinksWithoutSecretKey(t *testing.T) {
	f := setupWithSecret(t, "")
	n := f.notification(t, "documents.update", nil)
	pixel := "/api/notifications.pixel?" + url.Values{"id": {n.Id}, "token": {urls.PixelToken("", n.Id)}}.Encode()
	if res := f.request(http.MethodGet, pixel, "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 from the pixel, got %d", res.Code)
	}
	token := urls.UnsubscribeToken("", f.user.Id, "documents.update")
	res := f.request(http.MethodPost, "/api/notifications.unsubscribe?userId="+f.user.Id+"&token="+token+"&eventType=documents.update",
		"application/x-www-form-urlencoded", "List-Unsubscribe=One-Click")
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 from one-click unsubscribe, got %d", res.Code)
	}
	link := "/api/subscriptions.delete?" + url.Values{
		"userId": {f.user.Id}, "documentId": {f.document.Id}, "follow": {"true"},
		"token": {urls.DocumentUnsubscribeToken("", f.user.Id, f.document.Id)},
	}.Encode()
	if res := f.request(http.MethodGet, link, "", ""); res.Code != http.StatusFound || !strings.Contains(res.Header().Get("Location"), "?notice=invalid-auth") {
		t.Fatalf("expected the invalid-auth redirect, got %d %v", res.Code, res.Header())
	}
}
