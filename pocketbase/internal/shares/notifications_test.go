package shares_test

import (
	"net/http"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// These tests port server/queues/tasks/ShareSubscriptionNotificationsTask.test.ts.

// notify runs ShareSubscriptionNotificationsTask for a new revision of doc
// and returns the emails it queued.
func (f *fixture) notify(t *testing.T, doc *core.Record) []map[string]any {
	t.Helper()
	if !f.app.Settings().SMTP.Enabled {
		f.enableEmail(t)
	}
	if _, err := f.app.DB().Delete("_jobs", dbx.HashExp{"name": "EmailTask"}).Execute(); err != nil {
		t.Fatal(err)
	}
	ev := events.Event{Name: "revisions.create", DocumentID: doc.Id, TeamID: doc.GetString("teamId"), ModelID: "revision-id"}
	if err := shares.NotifySubscribers(f.app, auth.Config{URL: "http://outline.test"}, ev); err != nil {
		t.Fatal(err)
	}
	return f.emails(t)
}

// confirmed is a confirmed subscription to the share's document.
func (f *fixture) confirmed(t *testing.T, share *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"confirmedAt": types.NowDateTime()}
	for k, v := range extra {
		data[k] = v
	}
	return f.subscription(t, share, data)
}

func expectEmails(t *testing.T, emails []map[string]any, n int) {
	t.Helper()
	if len(emails) != n {
		t.Fatalf("expected %d emails, got %d: %v", n, len(emails), emails)
	}
}

func TestShareNotificationsSendToAConfirmedSubscriber(t *testing.T) {
	f := setup(t)
	share := f.subscribable(t, nil)
	sub := f.confirmed(t, share, nil)
	doc := f.find(t, "documents", share.GetString("documentId"))

	emails := f.notify(t, doc)
	expectEmails(t, emails, 1)
	props := emails[0]["props"].(map[string]any)
	if emails[0]["templateName"] != "ShareDocumentUpdatedEmail" || props["to"] != "user@example.com" ||
		props["shareSubscriptionId"] != sub.Id || props["revisionId"] != "revision-id" ||
		props["documentTitle"] != doc.GetString("title") || props["shareUrl"] != "http://outline.test/s/"+share.Id {
		t.Fatalf("unexpected email %v", emails[0])
	}
}

func TestShareNotificationsSkipUnconfirmedAndUnsubscribed(t *testing.T) {
	f := setup(t)
	unconfirmed := f.subscribable(t, nil)
	f.subscription(t, unconfirmed, nil)
	expectEmails(t, f.notify(t, f.find(t, "documents", unconfirmed.GetString("documentId"))), 0)

	unsubscribed := f.subscribable(t, nil)
	f.confirmed(t, unsubscribed, map[string]any{"unsubscribedAt": types.NowDateTime()})
	expectEmails(t, f.notify(t, f.find(t, "documents", unsubscribed.GetString("documentId"))), 0)
}

func TestShareNotificationsThrottleToOncePerSixHours(t *testing.T) {
	f := setup(t)
	recent := f.subscribable(t, nil)
	f.confirmed(t, recent, map[string]any{"lastNotifiedAt": types.NowDateTime().Add(-3 * time.Hour)})
	expectEmails(t, f.notify(t, f.find(t, "documents", recent.GetString("documentId"))), 0)

	old := f.subscribable(t, nil)
	f.confirmed(t, old, map[string]any{"lastNotifiedAt": types.NowDateTime().Add(-7 * time.Hour)})
	expectEmails(t, f.notify(t, f.find(t, "documents", old.GetString("documentId"))), 1)
}

func TestShareNotificationsUpdateLastNotifiedAt(t *testing.T) {
	f := setup(t)
	share := f.subscribable(t, nil)
	sub := f.confirmed(t, share, nil)
	doc := f.find(t, "documents", share.GetString("documentId"))

	expectEmails(t, f.notify(t, doc), 1)
	if f.find(t, "share_subscriptions", sub.Id).GetDateTime("lastNotifiedAt").IsZero() {
		t.Fatal("expected lastNotifiedAt to be set")
	}
	// The next revision is within the throttle.
	expectEmails(t, f.notify(t, doc), 0)
}

func TestShareNotificationsSendToEverySubscriber(t *testing.T) {
	f := setup(t)
	share := f.subscribable(t, nil)
	f.confirmed(t, share, map[string]any{"email": "sub1@example.com", "emailFingerprint": fingerprint("sub1@example.com")})
	f.confirmed(t, share, map[string]any{"email": "sub2@example.com", "emailFingerprint": fingerprint("sub2@example.com")})
	expectEmails(t, f.notify(t, f.find(t, "documents", share.GetString("documentId"))), 2)
}

func TestShareNotificationsNeedAPublishedShare(t *testing.T) {
	f := setup(t)
	unpublished := f.subscribable(t, map[string]any{"published": false})
	f.confirmed(t, unpublished, nil)
	expectEmails(t, f.notify(t, f.find(t, "documents", unpublished.GetString("documentId"))), 0)

	revoked := f.subscribable(t, nil)
	f.confirmed(t, revoked, nil)
	testutil.Set(t, f.app, revoked, "revokedAt", types.NowDateTime())
	expectEmails(t, f.notify(t, f.find(t, "documents", revoked.GetString("documentId"))), 0)

	// Nor without a share at all.
	expectEmails(t, f.notify(t, f.doc(t, f.open, f.member, nil)), 0)
}

func TestShareNotificationsCoverChildDocuments(t *testing.T) {
	f := setup(t)
	share := f.subscribable(t, map[string]any{"includeChildDocuments": true})
	parent := f.find(t, "documents", share.GetString("documentId"))
	f.confirmed(t, share, nil)
	child := f.doc(t, f.open, f.member, map[string]any{"parentDocumentId": parent.Id})

	emails := f.notify(t, child)
	expectEmails(t, emails, 1)
	want := "http://outline.test/s/" + share.Id + urls.DocumentPath(child.GetString("title"), child.GetString("urlId"))
	if url := emails[0]["props"].(map[string]any)["shareUrl"]; url != want {
		t.Fatalf("shareUrl %v, want %v", url, want)
	}

	// Not a sibling outside the subscription's scope.
	expectEmails(t, f.notify(t, f.doc(t, f.open, f.member, nil)), 0)

	// Nor an unpublished draft under it.
	draft := f.doc(t, f.open, f.member, map[string]any{"parentDocumentId": parent.Id, "publishedAt": ""})
	expectEmails(t, f.notify(t, draft), 0)
}

func TestShareNotificationsSkipDocumentsMovedOutOfTheShare(t *testing.T) {
	f := setup(t)
	collection := f.collection(t, f.admin, "Shared", "read_write")
	other := f.collection(t, f.admin, "Other", "read_write")
	doc := f.doc(t, collection, f.member, nil)
	share := f.share(t, f.member, map[string]any{"outlineCollectionId": collection.Id, "includeChildDocuments": true, "allowSubscriptions": true})
	f.confirmed(t, share, map[string]any{"documentId": doc.Id})
	expectEmails(t, f.notify(t, doc), 1)

	f.as(t, f.member).Post("/api/documents.move", map[string]any{"id": doc.Id, "collectionId": other.Id}).Expect(t, http.StatusOK)
	// Past the throttle, so only the move can stop the email.
	if _, err := f.app.DB().Update("share_subscriptions", dbx.Params{"lastNotifiedAt": ""}, nil).Execute(); err != nil {
		t.Fatal(err)
	}
	expectEmails(t, f.notify(t, f.find(t, "documents", doc.Id)), 0)
}

func TestShareNotificationsSkipCollectionsWithSharingOff(t *testing.T) {
	f := setup(t)
	share := f.subscribable(t, nil)
	f.confirmed(t, share, nil)
	testutil.Set(t, f.app, f.open, "sharing", false)
	expectEmails(t, f.notify(t, f.find(t, "documents", share.GetString("documentId"))), 0)
}
