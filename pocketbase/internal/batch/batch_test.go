package batch_test

// Ports server/routes/api/batch/batch.test.ts. Skipped: the lock timeout
// test (a Postgres lock timeout answered as a 503 request_timeout, which
// SQLite has no counterpart for).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/batch"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/stars"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// secretKey signs the CSRF tokens of cookie sessions.
const secretKey = "batch-test-secret"

// fixture is a workspace with an admin and a member, and a collection
// every member can edit holding two documents, wired as in main.go.
type fixture struct {
	app     core.App
	handler http.Handler

	admin, member *core.Record
	collection    *core.Record
	one, two      *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{SecretKey: secretKey, Content: stub, Collab: stub, Jobs: &testutil.Jobs{}}.WithDefaults(app)
	repo.RegisterHooks(app, deps.Events)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	stars.Register(app, deps)
	batch.Register(app, deps)

	f := &fixture{app: app, handler: testutil.Handler(t, app)}
	team := testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, team, "member@acme.test", "member")
	f.collection = f.newCollection(t, f.admin)
	f.one = f.doc(t, f.collection, f.member)
	f.two = f.doc(t, f.collection, f.member)
	return f
}

// newCollection creates a collection every member of user's workspace can
// edit.
func (f *fixture) newCollection(t *testing.T, user *core.Record) *core.Record {
	t.Helper()
	id := f.as(t, user).Post("/api/collections.create", map[string]any{"name": "Open", "permission": "read_write"}).
		Expect(t, http.StatusOK).Data()["id"].(string)
	return f.find(t, "collections", id)
}

var urlIDs = 0

// doc creates a published document in c by user and adds it to c's
// structure.
func (f *fixture) doc(t *testing.T, c, user *core.Record) *core.Record {
	t.Helper()
	urlIDs++
	d := testutil.Save(t, f.app, "documents", map[string]any{
		"title": fmt.Sprintf("Doc %d", urlIDs), "urlId": fmt.Sprintf("bat%07d", urlIDs),
		"teamId": user.GetString("teamId"), "createdById": user.Id, "lastModifiedById": user.Id,
		"publishedAt": types.NowDateTime(), "content": content.EmptyDoc, "outlineCollectionId": c.Id,
	})
	c = f.find(t, "collections", c.Id)
	var nodes []map[string]any
	_ = c.UnmarshalJSONField("documentStructure", &nodes)
	nodes = append(nodes, map[string]any{"id": d.Id, "title": d.GetString("title"), "url": "/doc/x-" + d.GetString("urlId"), "children": []any{}})
	c.Set("documentStructure", nodes)
	if err := f.app.Save(c); err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *fixture) find(t *testing.T, collection, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

// call is one entry of a batch.
type call = map[string]any

// batch posts calls as user and returns each call's result.
func (f *fixture) batch(t *testing.T, user *core.Record, calls ...call) []map[string]any {
	t.Helper()
	return f.as(t, user).Post("/api/batch", map[string]any{"requests": calls}).Expect(t, http.StatusOK).List()
}

func update(id, title string) call {
	return call{"method": "documents.update", "body": map[string]any{"id": id, "title": title}}
}

// expectFailure fails unless the result failed with status and, when set,
// the error id.
func expectFailure(t *testing.T, res map[string]any, status int, id string) {
	t.Helper()
	if res["ok"] != false || res["status"] != float64(status) || (id != "" && res["error"] != id) {
		t.Fatalf("expected a %d %s failure, got %v", status, id, res)
	}
}

// expectOK fails unless the result succeeded with data[key] == want.
func expectOK(t *testing.T, res map[string]any, key string, want any) {
	t.Helper()
	if res["ok"] != true || res["status"] != float64(http.StatusOK) || data(res)[key] != want {
		t.Fatalf("expected success with %s %v, got %v", key, want, res)
	}
}

// expectDenied fails unless the result was refused (403, or 404 for a
// document the user cannot see).
func expectDenied(t *testing.T, res map[string]any) {
	t.Helper()
	if res["ok"] != false || (res["status"] != float64(http.StatusForbidden) && res["status"] != float64(http.StatusNotFound)) ||
		res["error"] == nil {
		t.Fatalf("expected a denial, got %v", res)
	}
}

// foreignDoc creates a document in another workspace, and returns its
// creator too.
func (f *fixture) foreignDoc(t *testing.T) (stranger, doc *core.Record) {
	t.Helper()
	stranger = testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "stranger@other.test", "admin")
	return stranger, f.doc(t, f.newCollection(t, stranger), stranger)
}

func data(res map[string]any) map[string]any {
	d, _ := res["data"].(map[string]any)
	return d
}

func TestRequiresAuthentication(t *testing.T) {
	f := setup(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/batch", strings.NewReader(`{"requests":[{"method":"documents.info","body":{}}]}`))
	req.Header.Set("Content-Type", "application/json")
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
}

func TestRejectsEmptyBatch(t *testing.T) {
	f := setup(t)
	f.as(t, f.member).Post("/api/batch", map[string]any{"requests": []any{}}).Expect(t, http.StatusBadRequest)
	f.as(t, f.member).Post("/api/batch", nil).Expect(t, http.StatusBadRequest)
}

func TestRejectsBatchOverMaximumSize(t *testing.T) {
	f := setup(t)
	calls := make([]call, batch.MaxRequests+1)
	for i := range calls {
		calls[i] = call{"method": "documents.info", "body": map[string]any{"id": f.one.Id}}
	}
	res := f.as(t, f.member).Post("/api/batch", map[string]any{"requests": calls}).Expect(t, http.StatusBadRequest)
	if msg, _ := res.JSON["message"].(string); !strings.Contains(msg, fmt.Sprintf("at most %d", batch.MaxRequests)) {
		t.Fatalf("message %q", msg)
	}
}

func TestDispatchesEachRequest(t *testing.T) {
	f := setup(t)
	results := f.batch(t, f.member, update(f.one.Id, "One"), update(f.two.Id, "Two"))
	if len(results) != 2 {
		t.Fatalf("%d results, want 2", len(results))
	}
	expectOK(t, results[0], "id", f.one.Id)
	expectOK(t, results[0], "title", "One")
	if results[0]["policies"] == nil {
		t.Fatalf("no policies in %v", results[0])
	}
	expectOK(t, results[1], "title", "Two")
	if got := f.find(t, "documents", f.two.Id).GetString("title"); got != "Two" {
		t.Fatalf("title %q was not saved", got)
	}
}

func TestDispatchesAcrossResources(t *testing.T) {
	f := setup(t)
	results := f.batch(t, f.admin, update(f.one.Id, "Doc"),
		call{"method": "collections.update", "body": map[string]any{"id": f.collection.Id, "name": "Coll"}})
	expectOK(t, results[0], "title", "Doc")
	expectOK(t, results[1], "name", "Coll")
}

func TestIsolatesFailures(t *testing.T) {
	f := setup(t)
	_, other := f.foreignDoc(t)
	results := f.batch(t, f.member, update(f.one.Id, "Updated"), update(other.Id, "Denied"))
	expectOK(t, results[0], "title", "Updated")
	expectDenied(t, results[1])
}

func TestRejectsUnknownMethod(t *testing.T) {
	f := setup(t)
	res := f.batch(t, f.member, call{"method": "documents.nonexistent", "body": map[string]any{"id": f.one.Id}})
	expectFailure(t, res[0], http.StatusBadRequest, "invalid_request")
	if res[0]["message"] != "Method not permitted in batch: documents.nonexistent" {
		t.Fatalf("message %v", res[0]["message"])
	}
}

// An empty method is a call that is not permitted, as z.string() lets it
// through in the Node server; a missing method fails the batch.
func TestRejectsEmptyMethodInItsResult(t *testing.T) {
	f := setup(t)
	results := f.batch(t, f.member, call{"method": "", "body": map[string]any{}}, update(f.one.Id, "After"))
	expectFailure(t, results[0], http.StatusBadRequest, "invalid_request")
	expectOK(t, results[1], "title", "After")
	f.as(t, f.member).Post("/api/batch", map[string]any{"requests": []call{{"body": map[string]any{}}}}).
		Expect(t, http.StatusBadRequest)
}

// documents.list is a real route, but reads are not allowed in a batch.
func TestRejectsMethodNotAllowed(t *testing.T) {
	f := setup(t)
	expectFailure(t, f.batch(t, f.member, call{"method": "documents.list", "body": map[string]any{}})[0],
		http.StatusBadRequest, "invalid_request")
}

func TestDispatchesStars(t *testing.T) {
	f := setup(t)
	results := f.batch(t, f.member,
		call{"method": "stars.create", "body": map[string]any{"documentId": f.one.Id}}, update(f.one.Id, "Starred"))
	expectOK(t, results[0], "documentId", f.one.Id)
	expectOK(t, results[1], "title", "Starred")
}

func TestDispatchesPins(t *testing.T) {
	f := setup(t)
	expectOK(t, f.batch(t, f.admin, call{"method": "pins.create", "body": map[string]any{"documentId": f.one.Id}})[0], "documentId", f.one.Id)
}

func TestAppliesMovesInRequestOrder(t *testing.T) {
	f := setup(t)
	destination := f.newCollection(t, f.admin)
	var want []string
	for range 6 {
		want = append(want, f.doc(t, f.collection, f.member).Id)
	}
	slices.Reverse(want)
	var moves []call
	for _, id := range want {
		moves = append(moves, call{"method": "documents.move", "body": map[string]any{"id": id, "collectionId": destination.Id}})
	}
	for _, res := range f.batch(t, f.member, moves...) {
		if res["ok"] != true {
			t.Fatalf("move failed: %v", res)
		}
	}
	var nodes []map[string]any
	if err := f.find(t, "collections", destination.Id).UnmarshalJSONField("documentStructure", &nodes); err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(nodes))
	for i, n := range nodes {
		got[i], _ = n["id"].(string)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("structure %v, want %v", got, want)
	}
}

// Errors are what the same request gets outside a batch.
func TestTransformsErrorsAsTopLevelRoutes(t *testing.T) {
	f := setup(t)
	expectFailure(t, f.batch(t, f.member, call{"method": "documents.archive", "body": map[string]any{"id": "550e8400-e29b-41d4-a716-446655440000"}})[0],
		http.StatusNotFound, "not_found")
}

func TestHidesUnexpectedErrors(t *testing.T) {
	f := setup(t)
	f.app.OnRecordUpdate("documents").BindFunc(func(*core.RecordEvent) error { return errors.New("secret internals") })
	res := f.batch(t, f.member, update(f.one.Id, "Updated"))[0]
	expectFailure(t, res, http.StatusInternalServerError, "")
	if msg, _ := res["message"].(string); strings.Contains(msg, "secret internals") {
		t.Fatalf("message %q shows the error", msg)
	}
}

// A call whose route does not answer with JSON fails alone, and the calls
// that already ran keep their results.
func TestIsolatesResponsesThatAreNotJSON(t *testing.T) {
	f := setup(t)
	f.app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		se.Router.BindFunc(func(e *core.RequestEvent) error {
			if e.Request.URL.Path == "/api/pins.delete" {
				return e.String(http.StatusOK, "not json")
			}
			return e.Next()
		})
		return se.Next()
	})
	f.handler = testutil.Handler(t, f.app)

	results := f.batch(t, f.admin, update(f.one.Id, "Saved"), call{"method": "pins.delete", "body": map[string]any{"id": f.one.Id}})
	expectOK(t, results[0], "title", "Saved")
	expectFailure(t, results[1], http.StatusInternalServerError, "internal_server_error")
}

func TestSurfacesValidationErrors(t *testing.T) {
	f := setup(t)
	expectFailure(t, f.batch(t, f.member, call{"method": "documents.update", "body": map[string]any{}})[0], http.StatusBadRequest, "")
}

// Each call is limited by its own route's limit (documents.update allows
// 100 a minute), so a batch cannot get around it.
func TestRateLimitsEachRequestByItsMethod(t *testing.T) {
	f := setup(t)
	calls := make([]call, batch.MaxRequests)
	for i := range calls {
		calls[i] = update(f.one.Id, fmt.Sprint(i))
	}
	for range 4 {
		for _, res := range f.batch(t, f.member, calls...) {
			if res["ok"] != true {
				t.Fatalf("unexpected result %v", res)
			}
		}
	}
	expectFailure(t, f.batch(t, f.member, calls[0])[0], http.StatusTooManyRequests, "rate_limit_exceeded")
}

// Dispatching needs a session, which an API key is not.
func TestRejectsAPIKey(t *testing.T) {
	f := setup(t)
	key := "ol_api_" + strings.Repeat("k", 38)
	testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": f.member.Id, "hash": security.SHA256(key), "scope": []string{"write"}})
	c := testutil.NewClient(t, f.app, f.handler, f.member)
	c.Header.Set("Authorization", "Bearer "+key)
	c.Post("/api/batch", map[string]any{"requests": []call{update(f.one.Id, "x")}}).Expect(t, http.StatusForbidden)
}

// A token in a call's body is ignored: the call runs as the batch's user.
func TestIgnoresTokenInRequestBody(t *testing.T) {
	f := setup(t)
	stranger, other := f.foreignDoc(t)
	key := "ol_api_" + strings.Repeat("s", 38)
	testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": stranger.Id, "hash": security.SHA256(key)})

	expectDenied(t, f.batch(t, f.member, call{"method": "documents.update", "body": map[string]any{"id": other.Id, "title": "smuggled", "token": key}})[0])
	if got := f.find(t, "documents", other.Id).GetString("title"); got != other.GetString("title") {
		t.Fatalf("title changed to %q", got)
	}
}

// PocketBase's router middleware runs around the batch as around any other
// route, and its errors are answered in Outline's envelope.
func TestEnvelopesPocketBaseErrors(t *testing.T) {
	f := setup(t)
	s := f.app.Settings()
	s.RateLimits.Enabled = true
	s.RateLimits.Rules = []core.RateLimitRule{{Label: "/api/batch", MaxRequests: 1, Duration: 60}}
	if err := f.app.Save(s); err != nil {
		t.Fatal(err)
	}
	f.batch(t, f.member, update(f.one.Id, "One"))
	res := f.as(t, f.member).Post("/api/batch", map[string]any{"requests": []call{update(f.one.Id, "Two")}}).
		Expect(t, http.StatusTooManyRequests)
	if res.JSON["ok"] != false || res.JSON["error"] != "rate_limit_exceeded" {
		t.Fatalf("expected Outline's envelope, got %v", res.JSON)
	}
}

// The web client signs in with a cookie, so the batch and each of its calls
// need the CSRF token, which the calls get from the batch's headers.
func TestChecksCSRFForCookieSessions(t *testing.T) {
	f := setup(t)
	f.app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		api.BindCSRFToken(se.Router, secretKey)
		return se.Next()
	})
	f.handler = testutil.Handler(t, f.app)

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	var csrf *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "csrfToken" {
			csrf = c
		}
	}
	if csrf == nil {
		t.Fatalf("no CSRF cookie in %v", rec.Result().Cookies())
	}
	session := &http.Cookie{Name: auth.SessionCookie, Value: testutil.Session(t, f.app, f.member)}
	post := func(token string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"requests": []call{update(f.one.Id, "Cookie")}})
		req := httptest.NewRequest(http.MethodPost, "/api/batch", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(session)
		req.AddCookie(csrf)
		if token != "" {
			req.Header.Set(api.CSRFHeaderName, token)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := post(""); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "csrf_error") {
		t.Fatalf("without the token: %d %s", rec.Code, rec.Body.String())
	}
	rec = post(csrf.Value)
	var res struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); rec.Code != http.StatusOK || err != nil || len(res.Data) != 1 {
		t.Fatalf("with the token: %d %s", rec.Code, rec.Body.String())
	}
	expectOK(t, res.Data[0], "title", "Cookie")
}
