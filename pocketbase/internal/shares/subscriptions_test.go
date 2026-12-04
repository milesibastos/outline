package shares_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests port the #shares.subscribe, #shares.confirmSubscription and
// #shares.unsubscribe tests of server/routes/api/shares/shares.test.ts.

// enableEmail turns on SMTP, as EMAIL_ENABLED.
func (f *fixture) enableEmail(t *testing.T) {
	t.Helper()
	s := f.app.Settings()
	s.SMTP.Enabled = true
	s.SMTP.Host = "smtp.example.com"
	if err := f.app.Save(s); err != nil {
		t.Fatal(err)
	}
	mail.Register(f.app, jobs.New(f.app, jobs.Config{}))
}

// emails returns the queued EmailTask payloads.
func (f *fixture) emails(t *testing.T) []map[string]any {
	t.Helper()
	var payloads []string
	if err := f.app.DB().Select("payload").From("_jobs").Where(dbx.HashExp{"name": "EmailTask"}).Column(&payloads); err != nil {
		t.Fatal(err)
	}
	out := make([]map[string]any, len(payloads))
	for i, p := range payloads {
		if err := json.Unmarshal([]byte(p), &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// subscribable is a published share of a document, as buildShare makes.
func (f *fixture) subscribable(t *testing.T, extra map[string]any) *core.Record {
	t.Helper()
	doc := f.doc(t, f.open, f.member, nil)
	data := map[string]any{"documentId": doc.Id, "allowSubscriptions": true}
	maps.Copy(data, extra)
	return f.share(t, f.member, data)
}

// subscription saves a subscription to the share's document, as
// ShareSubscription.create does in the Node tests.
func (f *fixture) subscription(t *testing.T, share *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{
		"shareId":          share.Id,
		"documentId":       share.GetString("documentId"),
		"email":            "user@example.com",
		"emailFingerprint": fingerprint("user@example.com"),
		"secret":           security.RandomString(32),
	}
	maps.Copy(data, extra)
	return testutil.Save(t, f.app, "share_subscriptions", data)
}

// backdate sets a subscription's timestamps, as an update with silent: true.
func (f *fixture) backdate(t *testing.T, sub *core.Record, created, updated time.Duration) {
	t.Helper()
	at := func(d time.Duration) string { return types.NowDateTime().Add(-d).String() }
	_, err := f.app.DB().Update("share_subscriptions",
		dbx.Params{"createdAt": at(created), "updatedAt": at(updated)},
		dbx.HashExp{"id": sub.Id}).Execute()
	if err != nil {
		t.Fatal(err)
	}
}

// fingerprint is the sha256 of an already normalized address.
func fingerprint(normalized string) string { return security.SHA256(normalized) }

// token is generateConfirmToken ("confirm") or generateUnsubscribeToken
// ("unsubscribe").
func token(sub *core.Record, purpose string) string {
	return security.HS256(sub.GetString("shareId")+":"+sub.GetString("email")+":"+purpose, sub.GetString("secret"))
}

func (f *fixture) subscribe(t *testing.T, share *core.Record, email string) testutil.Response {
	t.Helper()
	return f.as(t, nil).Post("/api/shares.subscribe", map[string]any{
		"shareId": share.Id, "documentId": share.GetString("documentId"), "email": email,
	})
}

func (f *fixture) subscriptions(t *testing.T, share *core.Record) []*core.Record {
	t.Helper()
	recs, err := f.app.FindAllRecords("share_subscriptions", dbx.HashExp{"shareId": share.Id})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// link sends a request to an email link with the id, token and follow.
func (f *fixture) link(t *testing.T, method, endpoint string, sub *core.Record, tok string, follow bool) *httptest.ResponseRecorder {
	t.Helper()
	q := url.Values{"id": {sub.Id}, "token": {tok}}
	if follow {
		q.Set("follow", "true")
	}
	if method == http.MethodGet {
		return f.get(t, "/api/"+endpoint+"?"+q.Encode())
	}
	req := httptest.NewRequest(method, "/api/"+endpoint+"?"+q.Encode(), strings.NewReader("List-Unsubscribe=One-Click"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func expectRedirect(t *testing.T, res *httptest.ResponseRecorder, contains string) {
	t.Helper()
	if res.Code != http.StatusFound || !strings.Contains(res.Header().Get("Location"), contains) {
		t.Fatalf("expected a redirect with %q, got %d %q", contains, res.Code, res.Header().Get("Location"))
	}
}

func TestSubscribeValidates(t *testing.T) {
	f := setup(t)
	f.enableEmail(t)
	share := f.subscribable(t, nil)
	c := f.as(t, nil)
	res := c.Post("/api/shares.subscribe", map[string]any{
		"shareId": "Foo!", "documentId": share.GetString("documentId"), "email": "subscriber@example.com",
	}).Expect(t, http.StatusBadRequest)
	expectMessage(t, res, "shareId: Must be a valid UUID or share slug")
	f.subscribe(t, share, "not-an-email").Expect(t, http.StatusBadRequest)
}

func TestSubscribeNeedsEmail(t *testing.T) {
	f := setup(t)
	res := f.subscribe(t, f.subscribable(t, nil), "user@example.com").Expect(t, http.StatusBadRequest)
	expectMessage(t, res, "Email is not configured")
}

func TestSubscribeCreatesASubscription(t *testing.T) {
	f := setup(t)
	f.enableEmail(t)
	share := f.subscribable(t, nil)
	res := f.subscribe(t, share, "subscriber@example.com").Expect(t, http.StatusOK)
	if res.JSON["success"] != true {
		t.Fatalf("expected success, got %v", res.JSON)
	}
	subs := f.subscriptions(t, share)
	if len(subs) != 1 || subs[0].GetString("email") != "subscriber@example.com" || !subs[0].GetDateTime("confirmedAt").IsZero() {
		t.Fatalf("expected an unconfirmed subscription, got %v", subs)
	}
	emails := f.emails(t)
	if len(emails) != 1 {
		t.Fatalf("expected a confirmation email, got %d", len(emails))
	}
	job := emails[0]
	props := job["props"].(map[string]any)
	want := "http://outline.test/api/shares.confirmSubscription?id=" + subs[0].Id + "&token=" + token(subs[0], "confirm")
	if job["templateName"] != "ShareSubscriptionConfirmEmail" || props["to"] != "subscriber@example.com" || props["confirmUrl"] != want {
		t.Fatalf("unexpected email %v", job)
	}
}

func TestSubscribeOfAnUnpublishedShareIsNotFound(t *testing.T) {
	f := setup(t)
	f.enableEmail(t)
	f.subscribe(t, f.subscribable(t, map[string]any{"published": false}), "user@example.com").Expect(t, http.StatusNotFound)
}

func TestSubscribeNeedsSubscriptionsAllowed(t *testing.T) {
	f := setup(t)
	f.enableEmail(t)
	res := f.subscribe(t, f.subscribable(t, map[string]any{"allowSubscriptions": false}), "user@example.com").Expect(t, http.StatusBadRequest)
	expectMessage(t, res, "Subscriptions are not enabled for this share")
}

func TestSubscribeNormalizesTheFingerprint(t *testing.T) {
	f := setup(t)
	f.enableEmail(t)
	share := f.subscribable(t, nil)
	f.subscribe(t, share, "First.Last+tag@Example.com").Expect(t, http.StatusOK)
	if got := f.subscriptions(t, share)[0].GetString("emailFingerprint"); got != fingerprint("first.last@example.com") {
		t.Fatalf("unexpected fingerprint %s", got)
	}

	// Gmail ignores dots, so these are one address.
	f.subscribe(t, share, "user@gmail.com").Expect(t, http.StatusOK)
	f.subscribe(t, share, "u.s.e.r@googlemail.com").Expect(t, http.StatusOK)
	if n := len(f.subscriptions(t, share)); n != 2 {
		t.Fatalf("expected 2 subscriptions, got %d", n)
	}
}

func TestSubscribeWhenAlreadyConfirmed(t *testing.T) {
	f := setup(t)
	f.enableEmail(t)
	share := f.subscribable(t, nil)
	f.subscription(t, share, map[string]any{"confirmedAt": types.NowDateTime()})
	res := f.subscribe(t, share, "user@example.com").Expect(t, http.StatusOK)
	if res.JSON["success"] != true || len(f.emails(t)) != 0 {
		t.Fatal("expected a silent success")
	}
}

func TestSubscribeAgainAfterUnsubscribing(t *testing.T) {
	f := setup(t)
	f.enableEmail(t)
	share := f.subscribable(t, nil)
	sub := f.subscription(t, share, map[string]any{"confirmedAt": types.NowDateTime(), "unsubscribedAt": types.NowDateTime()})
	f.subscribe(t, share, "user@example.com").Expect(t, http.StatusOK)
	sub = f.find(t, "share_subscriptions", sub.Id)
	if !sub.GetDateTime("unsubscribedAt").IsZero() || !sub.GetDateTime("confirmedAt").IsZero() {
		t.Fatal("expected the subscription to wait for confirmation again")
	}
	if len(f.emails(t)) != 1 {
		t.Fatal("expected a confirmation email")
	}
}

func TestSubscribeResendsConfirmation(t *testing.T) {
	f := setup(t)
	f.enableEmail(t)
	share := f.subscribable(t, nil)

	// Stale: sent two hours ago.
	sub := f.subscription(t, share, nil)
	f.backdate(t, sub, 2*time.Hour, 2*time.Hour)
	f.subscribe(t, share, "user@example.com").Expect(t, http.StatusOK)
	if f.find(t, "share_subscriptions", sub.Id).GetString("secret") == sub.GetString("secret") {
		t.Fatal("expected a new secret")
	}

	// Created ten days ago and resent two hours ago: the wait is now five
	// days.
	f.backdate(t, sub, 10*24*time.Hour, 2*time.Hour)
	sub = f.find(t, "share_subscriptions", sub.Id)
	f.subscribe(t, share, "user@example.com").Expect(t, http.StatusOK)
	if f.find(t, "share_subscriptions", sub.Id).GetString("secret") != sub.GetString("secret") {
		t.Fatal("expected the confirmation not to be resent")
	}
	if n := len(f.emails(t)); n != 1 {
		t.Fatalf("expected 1 email, got %d", n)
	}
}

func TestSubscribeLimitsAddressesPerIP(t *testing.T) {
	f := setup(t)
	f.enableEmail(t)
	share := f.subscribable(t, nil)
	for _, email := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		f.subscribe(t, share, email).Expect(t, http.StatusOK)
	}
	res := f.subscribe(t, share, "d@example.com").Expect(t, http.StatusBadRequest)
	expectMessage(t, res, "You have reached the limit of subscriptions")
}

func TestConfirmSubscription(t *testing.T) {
	f := setup(t)
	share := f.subscribable(t, nil)
	sub := f.subscription(t, share, nil)

	// Without follow, the link is followed in the browser.
	if res := f.link(t, http.MethodGet, "shares.confirmSubscription", sub, token(sub, "confirm"), false); res.Code != http.StatusOK ||
		!strings.Contains(res.Body.String(), "follow=true") {
		t.Fatalf("expected a page that follows the link, got %d %s", res.Code, res.Body)
	}
	if !f.find(t, "share_subscriptions", sub.Id).GetDateTime("confirmedAt").IsZero() {
		t.Fatal("expected no confirmation before following")
	}

	expectRedirect(t, f.link(t, http.MethodGet, "shares.confirmSubscription", sub, "invalid-token", true), "notice=invalid-auth")
	if !f.find(t, "share_subscriptions", sub.Id).GetDateTime("confirmedAt").IsZero() {
		t.Fatal("expected an invalid token to be refused")
	}

	res := f.link(t, http.MethodGet, "shares.confirmSubscription", sub, token(sub, "confirm"), true)
	expectRedirect(t, res, "http://outline.test/s/"+share.Id+"?notice=subscribed")
	if f.find(t, "share_subscriptions", sub.Id).GetDateTime("confirmedAt").IsZero() {
		t.Fatal("expected the subscription confirmed")
	}
}

func TestConfirmSubscriptionWithAnExpiredToken(t *testing.T) {
	f := setup(t)
	sub := f.subscription(t, f.subscribable(t, nil), nil)
	f.backdate(t, sub, 25*time.Hour, 25*time.Hour)
	expectRedirect(t, f.link(t, http.MethodGet, "shares.confirmSubscription", sub, token(sub, "confirm"), true), "notice=expired-token")
}

func TestUnsubscribe(t *testing.T) {
	f := setup(t)
	share := f.subscribable(t, nil)
	sub := f.subscription(t, share, map[string]any{"confirmedAt": types.NowDateTime()})

	expectRedirect(t, f.link(t, http.MethodGet, "shares.unsubscribe", sub, "invalid-token", true), "notice=invalid-auth")
	if !f.find(t, "share_subscriptions", sub.Id).GetDateTime("unsubscribedAt").IsZero() {
		t.Fatal("expected an invalid token to be refused")
	}
	expectRedirect(t, f.link(t, http.MethodGet, "shares.unsubscribe", sub, token(sub, "unsubscribe"), true),
		"http://outline.test/s/"+share.Id+"?notice=unsubscribed")
	if f.find(t, "share_subscriptions", sub.Id).GetDateTime("unsubscribedAt").IsZero() {
		t.Fatal("expected the subscription unsubscribed")
	}
}

func TestUnsubscribeIgnoresTheSession(t *testing.T) {
	f := setup(t)
	share := f.subscribable(t, nil)
	sub := f.subscription(t, share, map[string]any{"confirmedAt": types.NowDateTime()})

	// The links have no auth middleware in Node: a suspended user's session
	// is not refused.
	session := testutil.Session(t, f.app, f.viewer)
	f.viewer.Set("suspendedAt", types.NowDateTime())
	if err := f.app.Save(f.viewer); err != nil {
		t.Fatal(err)
	}
	q := url.Values{"id": {sub.Id}, "token": {token(sub, "unsubscribe")}, "follow": {"true"}}
	req := httptest.NewRequest(http.MethodGet, "/api/shares.unsubscribe?"+q.Encode(), nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
	res := httptest.NewRecorder()
	f.handler.ServeHTTP(res, req)
	expectRedirect(t, res, "http://outline.test/s/"+share.Id+"?notice=unsubscribed")
}

func TestUnsubscribeWithAnEmptyFollow(t *testing.T) {
	f := setup(t)
	share := f.subscribable(t, nil)
	sub := f.subscription(t, share, map[string]any{"confirmedAt": types.NowDateTime()})

	// The page that follows the link adds follow=true after the empty one,
	// which must not answer with the page again.
	q := url.Values{"id": {sub.Id}, "token": {token(sub, "unsubscribe")}}
	expectRedirect(t, f.get(t, "/api/shares.unsubscribe?follow=&"+q.Encode()+"&follow=true"),
		"http://outline.test/s/"+share.Id+"?notice=unsubscribed")
}

func TestUnsubscribeWithOneClick(t *testing.T) {
	f := setup(t)
	sub := f.subscription(t, f.subscribable(t, nil), map[string]any{"confirmedAt": types.NowDateTime()})
	if res := f.link(t, http.MethodPost, "shares.unsubscribe", sub, "invalid-token", false); res.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", res.Code)
	}
	if !f.find(t, "share_subscriptions", sub.Id).GetDateTime("unsubscribedAt").IsZero() {
		t.Fatal("expected an invalid token to be refused")
	}
	if res := f.link(t, http.MethodPost, "shares.unsubscribe", sub, token(sub, "unsubscribe"), false); res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", res.Code, res.Body)
	}
	if f.find(t, "share_subscriptions", sub.Id).GetDateTime("unsubscribedAt").IsZero() {
		t.Fatal("expected the subscription unsubscribed")
	}
}
