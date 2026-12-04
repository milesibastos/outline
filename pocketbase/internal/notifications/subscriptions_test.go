package notifications_test

// Go versions of server/routes/api/subscriptions/subscriptions.test.ts.

import (
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/notifications"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// subscription is buildSubscription for f.user.
func (f *fixture) subscription(t *testing.T, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"userId": f.user.Id, "event": notifications.SubscriptionType}
	maps.Copy(data, extra)
	return testutil.Save(t, f.app, "subscriptions", data)
}

func (f *fixture) subscriptionsOf(t *testing.T, where dbx.HashExp) []*core.Record {
	t.Helper()
	recs, err := f.app.FindAllRecords("subscriptions", where)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func expectValidation(t *testing.T, res testutil.Response, message string) {
	t.Helper()
	res.Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "validation_error" || res.JSON["message"] != message {
		t.Fatalf("expected %q, got %v", message, res.JSON)
	}
}

func TestCreateSubscription(t *testing.T) {
	f := setup(t)
	user := f.as(t, f.user)

	t.Run("for the whole collection", func(t *testing.T) {
		res := user.Post("/api/subscriptions.create", map[string]any{"collectionId": f.collection.Id, "event": "documents.update"}).Expect(t, http.StatusOK)
		if d := res.Data(); d["id"] == nil || d["userId"] != f.user.Id || d["collectionId"] != f.collection.Id || d["documentId"] != nil {
			t.Fatalf("unexpected subscription %v", d)
		}
	})

	t.Run("for a document, by url slug, emitting an event", func(t *testing.T) {
		res := user.Post("/api/subscriptions.create", map[string]any{"documentId": "hello-" + f.document.GetString("urlId"), "event": "documents.update"}).Expect(t, http.StatusOK)
		if d := res.Data(); d["userId"] != f.user.Id || d["documentId"] != f.document.Id {
			t.Fatalf("unexpected subscription %v", d)
		}
		ev := eventsNamed(t, f.app, "subscriptions.create")
		last := ev[len(ev)-1]
		if last.GetString("actorId") != f.user.Id || last.GetString("documentId") != f.document.Id || last.GetString("modelId") != res.Data()["id"] {
			t.Fatalf("unexpected event %v", last.PublicExport())
		}
	})

	t.Run("no duplicate subscriptions", func(t *testing.T) {
		before := len(eventsNamed(t, f.app, "subscriptions.create"))
		first := user.Post("/api/subscriptions.create", map[string]any{"documentId": f.document.Id, "event": "documents.update"}).Expect(t, http.StatusOK).Data()
		second := user.Post("/api/subscriptions.create", map[string]any{"documentId": f.document.Id, "event": "documents.update"}).Expect(t, http.StatusOK).Data()
		if first["id"] != second["id"] || len(f.subscriptionsOf(t, dbx.HashExp{"documentId": f.document.Id})) != 1 {
			t.Fatalf("expected one subscription, got %v and %v", first, second)
		}
		if after := len(eventsNamed(t, f.app, "subscriptions.create")); after != before {
			t.Fatalf("expected no new event, got %d", after-before)
		}
	})

	t.Run("not on invalid events", func(t *testing.T) {
		expectValidation(t, user.Post("/api/subscriptions.create", map[string]any{"documentId": f.document.Id, "event": "documents.publish"}),
			`event: Invalid input: expected "documents.update"`)
	})

	t.Run("400 without documentId or collectionId", func(t *testing.T) {
		expectValidation(t, user.Post("/api/subscriptions.create", map[string]any{"event": "documents.update"}),
			"body: one of collectionId or documentId is required")
	})

	t.Run("400 with both documentId and collectionId", func(t *testing.T) {
		expectValidation(t, user.Post("/api/subscriptions.create", map[string]any{"collectionId": f.collection.Id, "documentId": f.document.Id, "event": "documents.update"}),
			"body: only one of collectionId or documentId may be provided")
	})

	t.Run("not to a document of another workspace", func(t *testing.T) {
		team := testutil.Team(t, f.app, "Other")
		outsider := testutil.User(t, f.app, team, "outsider@other.test", "admin")
		f.as(t, outsider).Post("/api/subscriptions.create", map[string]any{"documentId": f.document.Id, "event": "documents.update"}).Expect(t, http.StatusForbidden)
		if subs := f.subscriptionsOf(t, dbx.HashExp{"userId": outsider.Id}); len(subs) != 0 {
			t.Fatalf("expected no subscription, got %d", len(subs))
		}
	})

	t.Run("restores a deleted subscription", func(t *testing.T) {
		doc := f.doc(t, f.collection, f.actor, "Restored", nil)
		deleted := f.subscription(t, map[string]any{"documentId": doc.Id, "deletedAt": types.NowDateTime()})
		res := user.Post("/api/subscriptions.create", map[string]any{"documentId": doc.Id, "event": "documents.update"}).Expect(t, http.StatusOK)
		if res.Data()["id"] != deleted.Id || !f.find(t, "subscriptions", deleted.Id).GetDateTime("deletedAt").IsZero() {
			t.Fatalf("expected the subscription to be restored, got %v", res.Data())
		}
	})
}

func TestSubscriptionInfo(t *testing.T) {
	f := setup(t)
	user := f.as(t, f.user)

	t.Run("for the collection", func(t *testing.T) {
		sub := f.subscription(t, map[string]any{"outlineCollectionId": f.collection.Id})
		res := user.Post("/api/subscriptions.info", map[string]any{"collectionId": f.collection.Id, "event": "documents.update"}).Expect(t, http.StatusOK)
		if d := res.Data(); d["id"] != sub.Id || d["collectionId"] != f.collection.Id || d["event"] != "documents.update" {
			t.Fatalf("unexpected subscription %v", d)
		}
	})

	t.Run("for a document", func(t *testing.T) {
		sub := f.subscription(t, map[string]any{"documentId": f.document.Id})
		res := user.Post("/api/subscriptions.info", map[string]any{"documentId": f.document.Id, "event": "documents.update"}).Expect(t, http.StatusOK)
		if d := res.Data(); d["id"] != sub.Id || d["documentId"] != f.document.Id {
			t.Fatalf("unexpected subscription %v", d)
		}
	})

	t.Run("400 without documentId or collectionId", func(t *testing.T) {
		expectValidation(t, user.Post("/api/subscriptions.info", map[string]any{"event": "documents.update"}),
			"body: one of collectionId or documentId is required")
	})

	t.Run("204 without a subscription", func(t *testing.T) {
		doc := f.doc(t, f.collection, f.actor, "Unsubscribed", nil)
		res := user.Post("/api/subscriptions.info", map[string]any{"documentId": doc.Id, "event": "documents.update"})
		if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
			t.Fatalf("expected an empty 204, got %d %s", res.Code, res.Body.String())
		}
	})

	t.Run("not for outsiders", func(t *testing.T) {
		team := testutil.Team(t, f.app, "Outside")
		viewer := testutil.User(t, f.app, team, "viewer@outside.test", "member")
		res := f.as(t, viewer).Post("/api/subscriptions.info", map[string]any{"documentId": f.document.Id, "event": "documents.update"}).Expect(t, http.StatusForbidden)
		if res.JSON["error"] != "authorization_error" || res.JSON["message"] != "Authorization error" {
			t.Fatalf("unexpected response %v", res.JSON)
		}
	})

	t.Run("not on invalid events", func(t *testing.T) {
		expectValidation(t, user.Post("/api/subscriptions.info", map[string]any{"documentId": f.document.Id, "event": "documents.publish"}),
			`event: Invalid input: expected "documents.update"`)
	})
}

func TestListSubscriptions(t *testing.T) {
	f := setup(t)
	user := f.as(t, f.user)
	sub := f.subscription(t, map[string]any{"documentId": f.document.Id})
	// Another user's subscription and a deleted one are not listed.
	f.subscription(t, map[string]any{"documentId": f.document.Id, "userId": f.actor.Id})

	t.Run("the user's subscriptions to the document", func(t *testing.T) {
		res := user.Post("/api/subscriptions.list", map[string]any{"documentId": f.document.Id, "event": "documents.update"}).Expect(t, http.StatusOK)
		if list := res.List(); len(list) != 1 || list[0]["id"] != sub.Id || list[0]["userId"] != f.user.Id {
			t.Fatalf("unexpected subscriptions %v", list)
		}
		if _, ok := res.JSON["pagination"].(map[string]any)["total"]; ok {
			t.Fatalf("expected no total, got %v", res.JSON["pagination"])
		}
	})

	t.Run("not on invalid events", func(t *testing.T) {
		expectValidation(t, user.Post("/api/subscriptions.list", map[string]any{"documentId": f.document.Id, "event": "documents.publish"}),
			`event: Invalid input: expected "documents.update"`)
	})

	t.Run("not on another workspace's document", func(t *testing.T) {
		team := testutil.Team(t, f.app, "Outside")
		outsider := testutil.User(t, f.app, team, "outsider@outside.test", "member")
		f.as(t, outsider).Post("/api/subscriptions.list", map[string]any{"documentId": f.document.Id, "event": "documents.update"}).Expect(t, http.StatusForbidden)
	})

	t.Run("400 without documentId or collectionId", func(t *testing.T) {
		expectValidation(t, user.Post("/api/subscriptions.list", map[string]any{"event": "documents.update"}),
			"body: one of collectionId or documentId is required")
	})
}

func TestDeleteSubscriptionLink(t *testing.T) {
	f := setup(t)
	link := func(documentID string) string {
		return "/api/subscriptions.delete?" + url.Values{
			"userId": {f.user.Id}, "documentId": {documentID}, "follow": {"true"},
			"token": {urls.DocumentUnsubscribeToken(secret, f.user.Id, documentID)},
		}.Encode()
	}
	expectRedirect := func(t *testing.T, documentID string) {
		t.Helper()
		res := f.request(http.MethodGet, link(documentID), "", "")
		if res.Code != http.StatusFound || res.Header().Get("Location") != "https://outline.test/home?notice=unsubscribe-document" {
			t.Fatalf("unexpected response %d %v %s", res.Code, res.Header(), res.Body.String())
		}
	}
	optOut := func(t *testing.T, documentID string) *core.Record {
		t.Helper()
		subs := f.subscriptionsOf(t, dbx.HashExp{"userId": f.user.Id, "documentId": documentID})
		if len(subs) != 1 || subs[0].GetDateTime("deletedAt").IsZero() {
			t.Fatalf("expected one opt-out, got %v", subs)
		}
		return subs[0]
	}

	t.Run("deletes the user's document subscription", func(t *testing.T) {
		draft := f.doc(t, f.collection, f.user, "Draft", map[string]any{"publishedAt": ""})
		sub := f.subscription(t, map[string]any{"documentId": draft.Id})
		expectRedirect(t, draft.Id)
		if optOut(t, draft.Id).Id != sub.Id {
			t.Fatal("expected the subscription itself to be deleted")
		}
		ev := eventsNamed(t, f.app, "subscriptions.delete")
		if len(ev) != 1 || ev[0].GetString("modelId") != sub.Id || ev[0].GetString("actorId") != f.user.Id {
			t.Fatalf("unexpected events %v", ev)
		}
	})

	t.Run("keeps the collection subscription and records a document opt-out", func(t *testing.T) {
		doc := f.doc(t, f.collection, f.actor, "In collection", nil)
		collectionSub := f.subscription(t, map[string]any{"outlineCollectionId": f.collection.Id})
		expectRedirect(t, doc.Id)
		if !f.find(t, "subscriptions", collectionSub.Id).GetDateTime("deletedAt").IsZero() {
			t.Fatal("expected the collection subscription to stay")
		}
		optOut(t, doc.Id)
	})

	t.Run("records a document opt-out when no subscription exists", func(t *testing.T) {
		doc := f.doc(t, f.collection, f.actor, "Never subscribed", nil)
		expectRedirect(t, doc.Id)
		optOut(t, doc.Id)
	})

	t.Run("refreshes the opt-out of a deleted subscription", func(t *testing.T) {
		doc := f.doc(t, f.collection, f.actor, "Deleted before", nil)
		deletedAt, _ := types.ParseDateTime(time.Now().Add(-24 * time.Hour))
		sub := f.subscription(t, map[string]any{"documentId": doc.Id, "deletedAt": deletedAt})
		expectRedirect(t, doc.Id)
		if got := optOut(t, doc.Id); got.Id != sub.Id || !got.GetDateTime("deletedAt").After(deletedAt) {
			t.Fatalf("expected a fresh opt-out, got %v", got.GetDateTime("deletedAt"))
		}
	})
}

// TestDeleteSubscriptionLinkChecks runs in its own app, as the link allows
// five requests a minute.
func TestDeleteSubscriptionLinkChecks(t *testing.T) {
	f := setup(t)
	link := "/api/subscriptions.delete?" + url.Values{
		"userId": {f.user.Id}, "documentId": {f.document.Id},
		"token": {urls.DocumentUnsubscribeToken(secret, f.user.Id, f.document.Id)},
	}.Encode()

	t.Run("follows on the client first", func(t *testing.T) {
		res := f.request(http.MethodGet, link, "", "")
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "follow=true") {
			t.Fatalf("unexpected response %d %s", res.Code, res.Body.String())
		}
	})

	t.Run("not with an invalid token", func(t *testing.T) {
		res := f.request(http.MethodGet, strings.Replace(link, "token=", "token=x", 1)+"&follow=true", "", "")
		if res.Code != http.StatusFound || !strings.Contains(res.Header().Get("Location"), "?notice=invalid-auth") {
			t.Fatalf("unexpected response %d %v", res.Code, res.Header())
		}
	})

	t.Run("validates the parameters", func(t *testing.T) {
		if res := f.request(http.MethodGet, "/api/subscriptions.delete?userId=nope", "", ""); res.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", res.Code)
		}
	})

	t.Run("not for a deleted user", func(t *testing.T) {
		gone := testutil.User(t, f.app, f.team, "gone@acme.test", "member")
		gone.Set("deletedAt", types.NowDateTime())
		if err := f.app.Save(gone); err != nil {
			t.Fatal(err)
		}
		target := "/api/subscriptions.delete?" + url.Values{
			"userId": {gone.Id}, "documentId": {f.document.Id}, "follow": {"true"},
			"token": {urls.DocumentUnsubscribeToken(secret, gone.Id, f.document.Id)},
		}.Encode()
		if res := f.request(http.MethodGet, target, "", ""); res.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", res.Code)
		}
		if subs := f.subscriptionsOf(t, dbx.HashExp{"userId": gone.Id}); len(subs) != 0 {
			t.Fatalf("expected no opt-out, got %d", len(subs))
		}
	})
}

// TestDeleteSubscriptionLinkRateLimit runs in its own app, so that it alone
// counts against the link's limit of five requests a minute.
func TestDeleteSubscriptionLinkRateLimit(t *testing.T) {
	f := setup(t)
	link := "/api/subscriptions.delete?" + url.Values{
		"userId": {f.user.Id}, "documentId": {f.document.Id},
		"token": {urls.DocumentUnsubscribeToken(secret, f.user.Id, f.document.Id)},
	}.Encode()
	for i := range 5 {
		if res := f.request(http.MethodGet, link, "", ""); res.Code != http.StatusOK {
			t.Fatalf("request %d: expected 200, got %d", i+1, res.Code)
		}
	}
	if res := f.request(http.MethodGet, link, "", ""); res.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", res.Code)
	}
}

// TestSubscribeChecksItsInput checks that Subscribe refuses a target that
// names no document or collection, which would otherwise match any of the
// user's document subscriptions, and a context without an actor.
func TestSubscribeChecksItsInput(t *testing.T) {
	f := setup(t)
	f.subscription(t, map[string]any{"documentId": f.document.Id})
	ctx := reqctx.WithActor(t.Context(), reqctx.Actor{UserID: f.user.Id, TeamID: f.team.Id})
	if _, err := notifications.Subscribe(ctx, f.app, notifications.Target{}, true); err == nil {
		t.Fatal("expected an error for an empty target")
	}
	both := notifications.Target{DocumentID: f.document.Id, CollectionID: f.collection.Id}
	if _, err := notifications.Subscribe(ctx, f.app, both, true); err == nil {
		t.Fatal("expected an error for a target with both ids")
	}
	if _, err := notifications.Subscribe(t.Context(), f.app, notifications.Target{DocumentID: f.document.Id}, true); err == nil {
		t.Fatal("expected an error without an actor")
	}
}

func TestDeleteSubscription(t *testing.T) {
	f := setup(t)
	user := f.as(t, f.user)

	t.Run("the user's document subscription", func(t *testing.T) {
		sub := f.subscription(t, map[string]any{"documentId": f.document.Id})
		res := user.Post("/api/subscriptions.delete", map[string]any{"id": sub.Id}).Expect(t, http.StatusOK)
		if res.JSON["success"] != true {
			t.Fatalf("unexpected response %v", res.JSON)
		}
		ev := eventsNamed(t, f.app, "subscriptions.delete")
		if len(ev) != 1 || ev[0].GetString("modelId") != sub.Id || ev[0].GetString("actorId") != f.user.Id ||
			ev[0].GetString("documentId") != f.document.Id || ev[0].GetString("teamId") != f.team.Id {
			t.Fatalf("unexpected events %v", ev)
		}
		// Deleted subscriptions are not found again.
		user.Post("/api/subscriptions.delete", map[string]any{"id": sub.Id}).Expect(t, http.StatusNotFound)
	})

	t.Run("the user's collection subscription", func(t *testing.T) {
		sub := f.subscription(t, map[string]any{"outlineCollectionId": f.collection.Id})
		user.Post("/api/subscriptions.delete", map[string]any{"id": sub.Id}).Expect(t, http.StatusOK)
		ev := eventsNamed(t, f.app, "subscriptions.delete")
		if last := ev[len(ev)-1]; last.GetString("modelId") != sub.Id || last.GetString("outlineCollectionId") != f.collection.Id {
			t.Fatalf("unexpected event %v", last.PublicExport())
		}
	})

	t.Run("not another user's subscription", func(t *testing.T) {
		sub := f.subscription(t, map[string]any{"documentId": f.document.Id, "userId": f.actor.Id})
		res := user.Post("/api/subscriptions.delete", map[string]any{"id": sub.Id}).Expect(t, http.StatusForbidden)
		if res.JSON["error"] != "authorization_error" {
			t.Fatalf("unexpected response %v", res.JSON)
		}
	})
}

// TestSubscribeRespectsOptOut checks subscriptionCreator with resubscribe
// false, as event processors call it: a prior unsubscribe is kept.
func TestSubscribeRespectsOptOut(t *testing.T) {
	f := setup(t)
	deleted := f.subscription(t, map[string]any{"documentId": f.document.Id, "deletedAt": types.NowDateTime()})
	ctx := reqctx.WithActor(t.Context(), reqctx.Actor{UserID: f.user.Id, TeamID: f.team.Id})
	sub, err := notifications.Subscribe(ctx, f.app, notifications.Target{DocumentID: f.document.Id}, false)
	if err != nil {
		t.Fatal(err)
	}
	if sub.Id != deleted.Id || sub.GetDateTime("deletedAt").IsZero() {
		t.Fatalf("expected the opt-out to stay, got %v", sub.PublicExport())
	}
	if ev := eventsNamed(t, f.app, "subscriptions.create"); len(ev) != 0 {
		t.Fatalf("expected no event, got %d", len(ev))
	}
}
