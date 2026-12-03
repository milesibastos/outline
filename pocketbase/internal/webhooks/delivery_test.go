package webhooks_test

// Mirrors plugins/webhooks/server/processors/WebhookProcessor.test.ts and
// plugins/webhooks/server/tasks/DeliverWebhookTask.test.ts.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/webhooks"
)

// receiver is a webhook endpoint that records what it is sent.
type receiver struct {
	*httptest.Server
	mu       sync.Mutex
	requests []received
}

type received struct {
	header http.Header
	body   []byte
}

// receive starts an endpoint that answers every delivery with respond.
func receive(t *testing.T, respond func(w http.ResponseWriter)) *receiver {
	t.Helper()
	r := &receiver{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.requests = append(r.requests, received{req.Header.Clone(), body})
		r.mu.Unlock()
		if respond == nil {
			w.WriteHeader(http.StatusOK)
			return
		}
		respond(w)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) got() []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]received(nil), r.requests...)
}

// body decodes the only delivery received.
func (r *receiver) body(t *testing.T) map[string]any {
	t.Helper()
	got := r.got()
	if len(got) != 1 {
		t.Fatalf("%d deliveries, want 1", len(got))
	}
	var out map[string]any
	if err := json.Unmarshal(got[0].body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func respond(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

type deliveryFixture struct {
	*fixture
	queue *jobs.Queue
	jobs  *testutil.Jobs
	d     webhooks.Deliverer
}

// setupDelivery registers the tasks on a queue that is never started, so
// the tests run them directly. client is nil for the default client.
func setupDelivery(t *testing.T, client *http.Client) *deliveryFixture {
	t.Helper()
	f := &deliveryFixture{fixture: setup(t, false), jobs: &testutil.Jobs{}}
	f.queue = jobs.New(f.app, jobs.Config{})
	deps := service.Deps{
		Auth: auth.Config{URL: "http://localhost:3000"}, SecretKey: secretKey, Content: &content.Stub{}, Jobs: f.jobs,
	}.WithDefaults(f.app)
	f.d = webhooks.NewDeliverer(f.queue, deps, webhooks.DeliveryConfig{
		FailureWindow: 24 * time.Hour, FailureRate: 80, Client: client,
	})
	return f
}

// scheduled returns the props of the DeliverWebhookTask jobs queued.
func (f *deliveryFixture) scheduled(t *testing.T) []map[string]any {
	t.Helper()
	var rows []struct {
		Payload string `db:"payload"`
	}
	err := f.app.DB().Select("payload").From(jobs.Collection).
		Where(dbx.HashExp{"name": "DeliverWebhookTask"}).OrderBy("created").All(&rows)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]map[string]any, len(rows))
	for i, r := range rows {
		if err := json.Unmarshal([]byte(r.Payload), &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func (f *deliveryFixture) deliveries(t *testing.T, sub *core.Record) []*core.Record {
	t.Helper()
	recs, err := f.app.FindRecordsByFilter(webhooks.Deliveries, "webhookSubscriptionId = {:id}", "-createdAt,-id", 0, 0,
		dbx.Params{"id": sub.Id})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func (f *deliveryFixture) collection(t *testing.T, owner *core.Record, personal bool) *core.Record {
	t.Helper()
	data := map[string]any{
		"name": "Collection", "urlId": core.GenerateDefaultRandomId()[:10], "teamId": f.team.Id,
		"createdById": owner.Id, "permission": "read_write",
	}
	if personal {
		data["ownerId"], data["permission"] = owner.Id, ""
	}
	return testutil.Save(t, f.app, "collections", data)
}

func (f *deliveryFixture) document(t *testing.T, owner, collection *core.Record) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, "documents", map[string]any{
		"title": "Doc", "urlId": core.GenerateDefaultRandomId()[:10], "teamId": f.team.Id,
		"createdById": owner.Id, "lastModifiedById": owner.Id, "outlineCollectionId": collection.Id,
		"publishedAt": types.NowDateTime(), "content": content.EmptyDoc,
	})
}

func (f *deliveryFixture) signin(user *core.Record) events.Event {
	return events.Event{Name: "users.signin", UserID: user.Id, TeamID: f.team.Id, ActorID: user.Id, IP: "127.0.0.1"}
}

func TestProcessorSchedulesADelivery(t *testing.T) {
	f := setupDelivery(t, nil)
	sub := f.subscription(t, map[string]any{"url": "http://example.com", "events": []string{"*"}})
	ev := f.signin(f.member)
	if err := f.d.Process(f.app, ev); err != nil {
		t.Fatal(err)
	}
	got := f.scheduled(t)
	if len(got) != 1 || got[0]["subscriptionId"] != sub.Id {
		t.Fatalf("scheduled %v", got)
	}
	if e, _ := got[0]["event"].(map[string]any); e["name"] != "users.signin" || e["userId"] != f.member.Id {
		t.Fatalf("event %v", got[0]["event"])
	}
}

func TestProcessorSkipsEventsNotSubscribedTo(t *testing.T) {
	f := setupDelivery(t, nil)
	f.subscription(t, map[string]any{"events": []string{"users.create"}})
	if err := f.d.Process(f.app, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	if got := f.scheduled(t); len(got) != 0 {
		t.Fatalf("scheduled %v", got)
	}
}

func TestProcessorSchedulesOneDeliveryPerSubscription(t *testing.T) {
	f := setupDelivery(t, nil)
	one := f.subscription(t, nil)
	two := f.subscription(t, nil)
	// Disabled, deleted and other teams' subscriptions get nothing.
	f.subscription(t, map[string]any{"enabled": false})
	f.subscription(t, map[string]any{"deletedAt": types.NowDateTime()})
	other := testutil.Team(t, f.app, "Other")
	f.subscription(t, map[string]any{"teamId": other.Id})

	if err := f.d.Process(f.app, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	got := f.scheduled(t)
	ids := map[any]bool{}
	for _, p := range got {
		ids[p["subscriptionId"]] = true
	}
	if len(got) != 2 || !ids[one.Id] || !ids[two.Id] {
		t.Fatalf("scheduled %v", got)
	}
}

func TestShouldQueue(t *testing.T) {
	f := setupDelivery(t, nil)
	ev := f.signin(f.member)
	if webhooks.ShouldQueue(f.app, ev) {
		t.Fatal("queued for a team with no subscriptions")
	}
	f.subscription(t, map[string]any{"events": []string{"documents.create"}})
	if webhooks.ShouldQueue(f.app, ev) {
		t.Fatal("queued with no matching subscription")
	}
	f.subscription(t, map[string]any{"events": []string{"users"}})
	if !webhooks.ShouldQueue(f.app, ev) {
		t.Fatal("not queued with a matching subscription")
	}
	// Events that are never delivered get no job.
	f.subscription(t, map[string]any{"events": []string{"*"}})
	if webhooks.ShouldQueue(f.app, events.Event{Name: "documents.update.debounced", TeamID: f.team.Id}) {
		t.Fatal("queued an ignored event")
	}
}

// An event matching no subscription does not even get a WebhookProcessor job.
func TestPublishSkipsTeamsWithoutSubscriptions(t *testing.T) {
	f := setupDelivery(t, nil)
	count := func() int64 {
		n, _ := f.app.CountRecords(jobs.Collection, dbx.HashExp{"name": "WebhookProcessor"})
		return n
	}
	if err := f.queue.Publish(f.app, f.signin(f.member)); err != nil || count() != 0 {
		t.Fatalf("queued %d, %v", count(), err)
	}
	f.subscription(t, nil)
	if err := f.queue.Publish(f.app, f.signin(f.member)); err != nil || count() != 1 {
		t.Fatalf("queued %d, %v", count(), err)
	}
}

func TestProcessorSkipsPersonalCollections(t *testing.T) {
	f := setupDelivery(t, nil)
	personal := f.collection(t, f.member, true)
	doc := f.document(t, f.member, personal)
	for _, by := range []*core.Record{f.admin, f.member} {
		f.subscription(t, map[string]any{"createdById": by.Id})
	}
	attachment := testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": f.team.Id, "userId": f.member.Id, "documentId": doc.Id, "key": "uploads/a.png",
		"contentType": "image/png", "size": 1, "acl": "private",
	})
	for _, ev := range []events.Event{
		{Name: "documents.update", DocumentID: doc.Id, CollectionID: personal.Id, TeamID: f.team.Id, ActorID: f.member.Id},
		{Name: "attachments.create", ModelID: attachment.Id, TeamID: f.team.Id, ActorID: f.member.Id},
		{Name: "collections.update", ModelID: personal.Id, CollectionID: personal.Id, TeamID: f.team.Id, ActorID: f.member.Id},
	} {
		if err := f.d.Process(f.app, ev); err != nil {
			t.Fatal(err)
		}
		if got := f.scheduled(t); len(got) != 0 {
			t.Fatalf("%s scheduled %v", ev.Name, got)
		}
	}
}

func TestDeliverySkipsDocumentsMovedToAPersonalCollection(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	previous := f.collection(t, f.member, false)
	doc := f.document(t, f.member, f.collection(t, f.member, true))

	// The event was queued before the document moved to the personal collection.
	ev := events.Event{Name: "documents.update", DocumentID: doc.Id, CollectionID: previous.Id, TeamID: f.team.Id, ActorID: f.member.Id}
	if err := f.d.Perform(f.app, sub.Id, ev); err != nil {
		t.Fatal(err)
	}
	if len(r.got()) != 0 || len(f.deliveries(t, sub)) != 0 {
		t.Fatalf("delivered %d, recorded %d", len(r.got()), len(f.deliveries(t, sub)))
	}
}

func TestDeliveryHitsTheURLAndRecordsIt(t *testing.T) {
	r := receive(t, respond(http.StatusOK, "SUCCESS"))
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}

	body := r.body(t)
	payload, _ := body["payload"].(map[string]any)
	model, _ := payload["model"].(map[string]any)
	if body["webhookSubscriptionId"] != sub.Id || body["event"] != "users.signin" || payload["id"] != f.member.Id || model["id"] != f.member.Id {
		t.Fatalf("body %v", body)
	}
	if body["actorId"] != f.member.Id || body["id"] == "" || body["createdAt"] == "" {
		t.Fatalf("body %v", body)
	}
	if h := r.got()[0].header; h.Get("Content-Type") != "application/json" || h.Get("Outline-Signature") != "" {
		t.Fatalf("headers %v", h)
	}

	deliveries := f.deliveries(t, sub)
	if len(deliveries) != 1 {
		t.Fatalf("%d deliveries", len(deliveries))
	}
	d := deliveries[0]
	if d.Id != body["id"] || d.GetString("status") != "success" || d.GetInt("statusCode") != 200 || d.GetString("responseBody") != "SUCCESS" {
		t.Fatalf("delivery %v", d.PublicExport())
	}
	var headers map[string]string
	_ = d.UnmarshalJSONField("responseHeaders", &headers)
	if headers["content-length"] != "7" {
		t.Fatalf("response headers %v", headers)
	}
	var sent map[string]any
	_ = d.UnmarshalJSONField("requestBody", &sent)
	if sent["event"] != "users.signin" {
		t.Fatalf("request body %v", sent)
	}
}

func TestDeliveryTruncatesStoredResponses(t *testing.T) {
	for _, c := range []struct {
		name       string
		size       int
		wantStored string
	}{
		{"truncated", 5000, strings.Repeat("a", 1024)},
		// Over the read limit, nothing is kept, as node-fetch's size limit.
		{"over the size limit", 128 * 1024, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := receive(t, respond(http.StatusOK, strings.Repeat("a", c.size)))
			f := setupDelivery(t, r.Client())
			sub := f.subscription(t, map[string]any{"url": r.URL})
			if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
				t.Fatal(err)
			}
			d := f.deliveries(t, sub)[0]
			if d.GetString("status") != "success" || d.GetInt("statusCode") != 200 || d.GetString("responseBody") != c.wantStored {
				t.Fatalf("delivery %s, %d, %d bytes", d.GetString("status"), d.GetInt("statusCode"), len(d.GetString("responseBody")))
			}
		})
	}
}

func TestDeliverySignsWithTheSecret(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL, "secret": "secret"})
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	got := r.got()
	if len(got) != 1 {
		t.Fatalf("%d deliveries", len(got))
	}
	sig := got[0].header.Get("Outline-Signature")
	m := regexp.MustCompile(`^t=([0-9]+),s=([a-z0-9]+)$`).FindStringSubmatch(sig)
	if m == nil {
		t.Fatalf("signature %q", sig)
	}
	// Receivers check s against an HMAC of "<t>.<body>".
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write([]byte(m[1] + "."))
	mac.Write(got[0].body)
	if want := hex.EncodeToString(mac.Sum(nil)); m[2] != want {
		t.Fatalf("signature %s, want %s", m[2], want)
	}
}

func TestSignature(t *testing.T) {
	// Computed with WebhookSubscription.signature in Node.
	got := webhooks.Signature("secret", []byte(`{"a":1}`), time.UnixMilli(1700000000000))
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write([]byte(`1700000000000.{"a":1}`))
	if want := "t=1700000000000,s=" + hex.EncodeToString(mac.Sum(nil)); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestDeliveryIncludesTheDocumentCollection(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	c := f.collection(t, f.member, false)
	doc := f.document(t, f.member, c)
	comment := testutil.Save(t, f.app, "comments", map[string]any{
		"documentId": doc.Id, "createdById": f.member.Id,
		"data": map[string]any{"type": "doc", "content": []any{}},
	})
	revision := testutil.Save(t, f.app, "revisions", map[string]any{
		"documentId": doc.Id, "userId": f.member.Id, "title": "Doc", "content": content.EmptyDoc,
	})

	for _, c2 := range []struct {
		name string
		id   string
	}{{"comments.create", comment.Id}, {"revisions.create", revision.Id}} {
		t.Run(c2.name, func(t *testing.T) {
			r.mu.Lock()
			r.requests = nil
			r.mu.Unlock()
			ev := events.Event{Name: c2.name, ModelID: c2.id, DocumentID: doc.Id, TeamID: f.team.Id, ActorID: f.member.Id}
			if err := f.d.Perform(f.app, sub.Id, ev); err != nil {
				t.Fatal(err)
			}
			payload, _ := r.body(t)["payload"].(map[string]any)
			model, _ := payload["model"].(map[string]any)
			if payload["id"] != c2.id || model["collectionId"] != c.Id || model["documentId"] != doc.Id {
				t.Fatalf("payload %v", payload)
			}
		})
	}
}

func TestDeliveryOfAMissingModel(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	ev := events.Event{Name: "users.delete", UserID: "deleteduser0001", TeamID: f.team.Id, ActorID: f.member.Id}
	if err := f.d.Perform(f.app, sub.Id, ev); err != nil {
		t.Fatal(err)
	}
	body := r.body(t)
	payload, _ := body["payload"].(map[string]any)
	if body["event"] != "users.delete" || payload["id"] != "deleteduser0001" || payload["model"] != nil {
		t.Fatalf("body %v", body)
	}
	if d := f.deliveries(t, sub); len(d) != 1 || d[0].GetString("status") != "success" {
		t.Fatalf("deliveries %v", d)
	}
}

func TestDeliverySkipsIgnoredEvents(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	ev := events.Event{Name: "api_keys.create", ModelID: "key", TeamID: f.team.Id, ActorID: f.member.Id}
	if err := f.d.Perform(f.app, sub.Id, ev); err != nil {
		t.Fatal(err)
	}
	if len(r.got()) != 0 || len(f.deliveries(t, sub)) != 0 {
		t.Fatal("an ignored event was delivered")
	}
}

func TestDeliveryToADisabledSubscription(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL, "enabled": false})
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	if len(r.got()) != 0 {
		t.Fatal("delivered to a disabled subscription")
	}
}

func TestFailedDeliveryIsRecorded(t *testing.T) {
	r := receive(t, respond(http.StatusInternalServerError, "FAILED"))
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.app.FindRecordById(webhooks.Subscriptions, sub.Id); !got.GetBool("enabled") {
		t.Fatal("one failure disabled the subscription")
	}
	d := f.deliveries(t, sub)
	if len(d) != 1 || d[0].GetString("status") != "failed" || d[0].GetInt("statusCode") != 500 || d[0].GetString("responseBody") != "FAILED" {
		t.Fatalf("deliveries %v", d)
	}
}

// The default client refuses private addresses, as the Node server's
// fetch, and the delivery is recorded as failed with no status code.
func TestDefaultClientRefusesPrivateAddresses(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, nil)
	sub := f.subscription(t, map[string]any{"url": r.URL})
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	if len(r.got()) != 0 {
		t.Fatal("delivered to a private address")
	}
	d := f.deliveries(t, sub)
	if len(d) != 1 || d[0].GetString("status") != "failed" || d[0].GetInt("statusCode") != 0 {
		t.Fatalf("deliveries %v", d)
	}
}

func TestRepeatedFailuresDisableTheSubscription(t *testing.T) {
	r := receive(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"message":"Failure"}`)
	})
	f := setupDelivery(t, r.Client())
	f.app.Settings().SMTP.Enabled = true
	sub := f.subscription(t, map[string]any{"url": r.URL, "name": "Alerts"})
	for range 25 {
		testutil.Save(t, f.app, webhooks.Deliveries, map[string]any{"webhookSubscriptionId": sub.Id, "status": "failed"})
	}
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.app.FindRecordById(webhooks.Subscriptions, sub.Id); got.GetBool("enabled") {
		t.Fatal("the subscription is still enabled")
	}
	d := f.deliveries(t, sub)
	if len(d) != 26 {
		t.Fatalf("%d deliveries", len(d))
	}
	var latest *core.Record
	for _, rec := range d {
		if rec.GetInt("statusCode") == 500 {
			latest = rec
		}
	}
	if latest == nil || latest.GetString("status") != "failed" || latest.GetString("responseBody") != `{"message":"Failure"}` {
		t.Fatalf("latest delivery %v", latest)
	}

	// The creator is told.
	emails := f.jobs.Named("EmailTask")
	if len(emails) != 1 {
		t.Fatalf("%d emails", len(emails))
	}
	e, _ := emails[0].(map[string]any)
	props, _ := e["props"].(map[string]any)
	if e["templateName"] != "WebhookDisabledEmail" || props["to"] != f.admin.GetString("email") || props["webhookName"] != "Alerts" {
		t.Fatalf("email %v", e)
	}
}

// Too few recent deliveries are not enough to disable a subscription.
func TestFewFailuresKeepTheSubscription(t *testing.T) {
	r := receive(t, respond(http.StatusInternalServerError, ""))
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	for range 8 {
		testutil.Save(t, f.app, webhooks.Deliveries, map[string]any{"webhookSubscriptionId": sub.Id, "status": "failed"})
	}
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.app.FindRecordById(webhooks.Subscriptions, sub.Id); !got.GetBool("enabled") {
		t.Fatal("9 failed deliveries disabled the subscription")
	}
}

// Disabling changes enabled alone: an update made while the delivery was in
// flight is kept, as subscription.disable() updates one column.
func TestDisablingKeepsChangesMadeDuringTheDelivery(t *testing.T) {
	var f *deliveryFixture
	var sub *core.Record
	r := receive(t, func(w http.ResponseWriter) {
		got, err := f.app.FindRecordById(webhooks.Subscriptions, sub.Id)
		if err != nil {
			t.Error(err)
		} else {
			got.Set("name", "Renamed")
			got.Set("url", "https://new.example.com")
			if err := f.app.Save(got); err != nil {
				t.Error(err)
			}
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	f = setupDelivery(t, r.Client())
	sub = f.subscription(t, map[string]any{"url": r.URL})
	for range 10 {
		testutil.Save(t, f.app, webhooks.Deliveries, map[string]any{"webhookSubscriptionId": sub.Id, "status": "failed"})
	}
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	got, err := f.app.FindRecordById(webhooks.Subscriptions, sub.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetBool("enabled") || got.GetString("name") != "Renamed" || got.GetString("url") != "https://new.example.com" {
		t.Fatalf("subscription %v", got.PublicExport())
	}
}

// A deleted creator is not emailed, as User is paranoid in Node.
func TestDisablingDoesNotEmailADeletedCreator(t *testing.T) {
	r := receive(t, respond(http.StatusInternalServerError, ""))
	f := setupDelivery(t, r.Client())
	f.app.Settings().SMTP.Enabled = true
	creator := testutil.User(t, f.app, f.team, "gone@acme.test", "admin")
	creator.Set("deletedAt", types.NowDateTime())
	if err := f.app.Save(creator); err != nil {
		t.Fatal(err)
	}
	sub := f.subscription(t, map[string]any{"url": r.URL, "createdById": creator.Id})
	for range 10 {
		testutil.Save(t, f.app, webhooks.Deliveries, map[string]any{"webhookSubscriptionId": sub.Id, "status": "failed"})
	}
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.app.FindRecordById(webhooks.Subscriptions, sub.Id); got.GetBool("enabled") {
		t.Fatal("the subscription is still enabled")
	}
	if emails := f.jobs.Named("EmailTask"); len(emails) != 0 {
		t.Fatalf("emailed %v", emails)
	}
}

// A delivery interrupted by the server stopping fails the job, which the
// queue runs again, and is not recorded as a failure of the subscriber.
func TestInterruptedDeliveryIsRetried(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.d.PerformContext(ctx, f.app, sub.Id, f.signin(f.member)); err == nil {
		t.Fatal("an interrupted delivery succeeded")
	}
	if d := f.deliveries(t, sub); len(d) != 0 {
		t.Fatalf("recorded %d deliveries", len(d))
	}
}

// A secret that cannot be decrypted fails the delivery, recorded as Node
// records it, rather than leaving a pending delivery for each retry.
func TestUndecryptableSecretFailsTheDelivery(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	sub.Set("secret", "not-encrypted")
	if err := f.app.Save(sub); err != nil {
		t.Fatal(err)
	}
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	if len(r.got()) != 0 {
		t.Fatal("sent an unsigned delivery")
	}
	d := f.deliveries(t, sub)
	if len(d) != 1 || d[0].GetString("status") != "failed" || d[0].GetInt("statusCode") != 0 {
		t.Fatalf("deliveries %v", d)
	}
}

// The stored body is cut at 1024 characters as JavaScript counts them, and
// a repeated header keeps every value, as Headers.entries() joins them.
func TestDeliveryStoresTextAndRepeatedHeaders(t *testing.T) {
	r := receive(t, func(w http.ResponseWriter) {
		w.Header().Add("X-Many", "a")
		w.Header().Add("X-Many", "b")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, strings.Repeat("é", 600)+strings.Repeat("😀", 600))
	})
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	if err := f.d.Perform(f.app, sub.Id, f.signin(f.member)); err != nil {
		t.Fatal(err)
	}
	d := f.deliveries(t, sub)[0]
	if want := strings.Repeat("é", 600) + strings.Repeat("😀", 212); d.GetString("responseBody") != want {
		t.Fatalf("stored %d bytes", len(d.GetString("responseBody")))
	}
	var headers map[string]string
	_ = d.UnmarshalJSONField("responseHeaders", &headers)
	if headers["x-many"] != "a, b" {
		t.Fatalf("response headers %v", headers)
	}
}

// Shares are presented as presentShare without options: a custom domain is
// the url, and lastAccessedAt, which only admins see, is left out.
func TestDeliveryOfAShare(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	doc := f.document(t, f.member, f.collection(t, f.member, false))
	share := testutil.Save(t, f.app, "shares", map[string]any{
		"teamId": f.team.Id, "userId": f.member.Id, "documentId": doc.Id, "published": true,
		"domain": "docs.acme.test", "lastAccessedAt": types.NowDateTime(),
	})
	ev := events.Event{Name: "shares.update", ModelID: share.Id, DocumentID: doc.Id, TeamID: f.team.Id, ActorID: f.member.Id}
	if err := f.d.Perform(f.app, sub.Id, ev); err != nil {
		t.Fatal(err)
	}
	payload, _ := r.body(t)["payload"].(map[string]any)
	model, _ := payload["model"].(map[string]any)
	if model["url"] != "http://docs.acme.test:3000" || model["documentId"] != doc.Id {
		t.Fatalf("share %v", model)
	}
	if _, ok := model["lastAccessedAt"]; ok {
		t.Fatalf("share %v", model)
	}
}

// Ports server/models/WebhookSubscription.test.ts. findEnabledByTeamId is
// the query behind ShouldQueue, without Node's Redis cache.
func TestWebhookSubscription(t *testing.T) {
	t.Run("matchEvent", func(t *testing.T) {
		for _, c := range []struct {
			title string
			names []string
			event string
			want  bool
		}{
			{"matches everything for a wildcard subscription", []string{"*"}, "users.signin", true},
			{"matches an exact event name", []string{"users.signin"}, "users.signin", true},
			{"matches a namespace prefix", []string{"users"}, "users.signin", true},
			{"does not match unrelated events", []string{"documents"}, "users.signin", false},
			{"does not match a partial namespace", []string{"document"}, "documents.create", false},
			{"does not match a sibling event", []string{"documents.create"}, "documents.update", false},
			{"matches any of several names", []string{"users", "documents"}, "documents.update", true},
			{"matches nothing without names", nil, "documents.create", false},
		} {
			t.Run(c.title, func(t *testing.T) {
				if got := webhooks.MatchEvent(c.names, c.event); got != c.want {
					t.Errorf("MatchEvent(%v, %s) = %v", c.names, c.event, got)
				}
			})
		}
	})

	t.Run("findEnabledByTeamId", func(t *testing.T) {
		t.Run("returns only enabled subscriptions for the team", func(t *testing.T) {
			f := setupDelivery(t, nil)
			f.subscription(t, map[string]any{"events": []string{"users"}})
			f.subscription(t, map[string]any{"events": []string{"documents"}, "enabled": false})
			if !webhooks.ShouldQueue(f.app, f.signin(f.member)) || webhooks.ShouldQueue(f.app, events.Event{Name: "documents.create", TeamID: f.team.Id, ActorID: f.admin.Id}) {
				t.Fatal("expected only the enabled subscription to match")
			}
		})
		t.Run("returns an empty array when the team has no subscriptions", func(t *testing.T) {
			f := setupDelivery(t, nil)
			if webhooks.ShouldQueue(f.app, f.signin(f.member)) {
				t.Fatal("queued for a team with no subscriptions")
			}
		})
		for _, c := range []struct {
			title, field string
			value        any
		}{
			{"reflects changes after a subscription is disabled", "enabled", false},
			{"reflects changes after a subscription is destroyed", "deletedAt", types.NowDateTime()},
		} {
			t.Run(c.title, func(t *testing.T) {
				f := setupDelivery(t, nil)
				sub := f.subscription(t, map[string]any{"events": []string{"users"}})
				if !webhooks.ShouldQueue(f.app, f.signin(f.member)) {
					t.Fatal("expected a match before the change")
				}
				testutil.Set(t, f.app, sub, c.field, c.value)
				if webhooks.ShouldQueue(f.app, f.signin(f.member)) {
					t.Fatalf("matched after setting %s", c.field)
				}
			})
		}
	})
}

// A change made through the API reaches the subscriber through the job
// queue: the audit event queues WebhookProcessor, which queues the delivery.
func TestDeliveryThroughTheQueue(t *testing.T) {
	r := receive(t, nil)
	app := testutil.App(t)
	q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond})
	t.Cleanup(q.Stop)
	deps := service.Deps{SecretKey: secretKey, Content: &content.Stub{}, Events: q, Jobs: q}.WithDefaults(app)
	events.Register(app, q, webhooks.Audited...)
	webhooks.Register(app, deps)
	webhooks.RegisterTasks(q, deps, webhooks.DeliveryConfig{FailureWindow: time.Hour, FailureRate: 80, Client: r.Client()})
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	team := testutil.Team(t, app, "Acme")
	admin := testutil.User(t, app, team, "admin@acme.test", "admin")
	client := testutil.NewClient(t, app, testutil.Handler(t, app), admin)

	// The new subscription is told of its own creation.
	res := client.Post("/api/webhookSubscriptions.create", map[string]any{
		"name": "Hook", "url": r.URL, "events": []string{"webhookSubscriptions"}, "secret": "shh",
	}).Expect(t, http.StatusOK)
	deadline := time.Now().Add(5 * time.Second)
	for len(r.got()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no delivery")
		}
		time.Sleep(10 * time.Millisecond)
	}
	body := r.body(t)
	payload, _ := body["payload"].(map[string]any)
	model, _ := payload["model"].(map[string]any)
	if body["event"] != "webhookSubscriptions.create" || payload["id"] != res.Data()["id"] || model["name"] != "Hook" {
		t.Fatalf("body %v", body)
	}
	if _, ok := model["secret"]; ok {
		t.Fatal("the payload has the secret")
	}
	if r.got()[0].header.Get("Outline-Signature") == "" {
		t.Fatal("the delivery is not signed")
	}
}

// A group membership event is delivered whether it names the group, as
// Node's do, or the group_users row, as the Go endpoints' do.
func TestDeliveryOfGroupMembershipEvents(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	sub := f.subscription(t, map[string]any{"url": r.URL})
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Eng", "teamId": f.team.Id, "createdById": f.admin.Id})
	testutil.Save(t, f.app, "group_users", map[string]any{
		"groupId": group.Id, "userId": f.member.Id, "createdById": f.admin.Id, "permission": "member",
	})
	// GroupUser.modelId is the group.
	ev := events.Event{Name: "groups.add_user", ModelID: group.Id, UserID: f.member.Id, TeamID: f.team.Id, ActorID: f.admin.Id}
	if err := f.d.Perform(f.app, sub.Id, ev); err != nil {
		t.Fatal(err)
	}
	payload, _ := r.body(t)["payload"].(map[string]any)
	g, _ := payload["group"].(map[string]any)
	u, _ := payload["user"].(map[string]any)
	m, _ := payload["model"].(map[string]any)
	if payload["id"] != f.member.Id+"-"+group.Id || g["id"] != group.Id || u["id"] != f.member.Id || m["groupId"] != group.Id {
		t.Fatalf("payload %v", payload)
	}
}

// deliver performs the event for a new subscription and returns the
// payload it sent.
func deliver(t *testing.T, f *deliveryFixture, r *receiver, ev events.Event) map[string]any {
	t.Helper()
	sub := f.subscription(t, map[string]any{"url": r.URL})
	r.mu.Lock()
	r.requests = nil
	r.mu.Unlock()
	if err := f.d.Perform(f.app, sub.Id, ev); err != nil {
		t.Fatal(err)
	}
	payload, _ := r.body(t)["payload"].(map[string]any)
	return payload
}

// Revisions are presented as presentRevision does: an emoji that older
// revisions kept in the title becomes the icon (parseTitle), and the text is
// headed by the stored title as DocumentHelper.toMarkdown heads it.
func TestDeliveryOfARevisionStripsTheTitleEmoji(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	doc := f.document(t, f.member, f.collection(t, f.member, false))
	revision := testutil.Save(t, f.app, "revisions", map[string]any{
		"documentId": doc.Id, "userId": f.member.Id, "title": "🚀 Launch", "content": content.EmptyDoc,
	})
	payload := deliver(t, f, r, events.Event{Name: "revisions.create", ModelID: revision.Id, DocumentID: doc.Id, TeamID: f.team.Id, ActorID: f.member.Id})
	model, _ := payload["model"].(map[string]any)
	if model["title"] != "Launch" || model["icon"] != "🚀" {
		t.Fatalf("title %v, icon %v", model["title"], model["icon"])
	}
	if text, _ := model["text"].(string); !strings.HasPrefix(text, "# 🚀 Launch\n\n") {
		t.Fatalf("text %q", text)
	}
}

// A collection's group membership event carries the group as modelId
// (GroupMembership.modelId) and the membership's id in data.membershipId.
func TestDeliveryOfCollectionGroupMembershipEvents(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	c := f.collection(t, f.member, false)
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Eng", "teamId": f.team.Id, "createdById": f.admin.Id})
	gm := testutil.Save(t, f.app, "group_permissions", map[string]any{
		"groupId": group.Id, "outlineCollectionId": c.Id, "createdById": f.admin.Id, "permission": "read",
	})
	for _, data := range []map[string]any{nil, {"membershipId": gm.Id}} {
		ev := events.Event{Name: "collections.add_group", ModelID: group.Id, CollectionID: c.Id, TeamID: f.team.Id, ActorID: f.admin.Id, Data: data}
		payload := deliver(t, f, r, ev)
		m, _ := payload["model"].(map[string]any)
		g, _ := payload["group"].(map[string]any)
		col, _ := payload["collection"].(map[string]any)
		if payload["id"] != group.Id || m["id"] != gm.Id || g["id"] != group.Id || col["id"] != c.Id {
			t.Fatalf("data %v: payload %v", data, payload)
		}
	}
}

// Teams are presented as presentTeam does, with the allowed domains.
func TestDeliveryOfATeamUpdate(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	testutil.Save(t, f.app, "team_domains", map[string]any{"teamId": f.team.Id, "name": "example.com", "createdById": f.admin.Id})
	payload := deliver(t, f, r, events.Event{Name: "teams.update", TeamID: f.team.Id, ActorID: f.admin.Id})
	model, _ := payload["model"].(map[string]any)
	if payload["id"] != f.team.Id || model["id"] != f.team.Id || !reflect.DeepEqual(model["allowedDomains"], []any{"example.com"}) {
		t.Fatalf("payload %v", payload)
	}
}

// File operations are named after their collection, else their document's
// display title, else their file.
func TestDeliveryOfAFileOperation(t *testing.T) {
	r := receive(t, nil)
	f := setupDelivery(t, r.Client())
	c := f.collection(t, f.member, false)
	doc := testutil.Save(t, f.app, "documents", map[string]any{
		"urlId": core.GenerateDefaultRandomId()[:10], "teamId": f.team.Id, "createdById": f.member.Id,
		"lastModifiedById": f.member.Id, "outlineCollectionId": c.Id, "content": content.EmptyDoc,
	})
	for _, tc := range []struct {
		fields map[string]any
		name   string
	}{
		{map[string]any{"outlineCollectionId": c.Id}, "Collection"},
		{map[string]any{"documentId": doc.Id}, "Untitled"},
		{map[string]any{"key": "uploads/export.zip"}, "export.zip"},
	} {
		data := map[string]any{"type": "export", "format": "outline-markdown", "state": "complete", "teamId": f.team.Id, "userId": f.member.Id}
		maps.Copy(data, tc.fields)
		op := testutil.Save(t, f.app, "file_operations", data)
		payload := deliver(t, f, r, events.Event{Name: "fileOperations.update", ModelID: op.Id, TeamID: f.team.Id, ActorID: f.member.Id})
		model, _ := payload["model"].(map[string]any)
		user, _ := model["user"].(map[string]any)
		if model["name"] != tc.name || user["id"] != f.member.Id {
			t.Fatalf("%v: payload %v", tc.fields, payload)
		}
	}
}
