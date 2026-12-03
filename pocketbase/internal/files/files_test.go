package files_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

const secret = "test-secret"

type env struct {
	t       *testing.T
	app     core.App
	storage *files.Storage
	handler http.Handler

	owner, colleague, admin, alien *core.Record
	doc, otherDoc                  *core.Record
}

// newEnv boots a PocketBase app with Outline's schema and the files package,
// resolving the request's actor from an X-Test-User header.
func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWith(t, nil)
}

// newEnvWith is newEnv with a hook to change the files config.
func newEnvWith(t *testing.T, configure func(*files.Config)) *env {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	e := &env{t: t, app: app}
	cfg := files.Config{
		SecretKey:     secret,
		URL:           "https://outline.test",
		KeyPrefix:     "outline",
		UploadMaxSize: 1000,
		ImportMaxSize: 5000,
		ResolveActor: func(re *core.RequestEvent) (*files.Actor, error) {
			id := re.Request.Header.Get("X-Test-User")
			if id == "" {
				return nil, nil
			}
			u, err := re.App.FindRecordById("users", id)
			if err != nil {
				return nil, nil
			}
			return &files.Actor{ID: u.Id, TeamID: u.GetString("teamId"), IsAdmin: u.GetString("role") == "admin"}, nil
		},
	}
	if configure != nil {
		configure(&cfg)
	}
	e.storage = files.RegisterWithConfig(app, cfg)

	team := e.save("teams", map[string]any{"name": "Acme"})
	otherTeam := e.save("teams", map[string]any{"name": "Other"})
	e.owner = e.user(team, "owner@acme.test", "member")
	e.colleague = e.user(team, "colleague@acme.test", "member")
	e.admin = e.user(team, "admin@acme.test", "admin")
	e.alien = e.user(otherTeam, "alien@other.test", "admin")
	e.doc = e.save("documents", map[string]any{"title": "Doc", "urlId": "doc1", "teamId": team.Id, "createdById": e.owner.Id, "lastModifiedById": e.owner.Id})
	e.otherDoc = e.save("documents", map[string]any{"title": "Doc", "urlId": "doc2", "teamId": otherTeam.Id, "createdById": e.alien.Id, "lastModifiedById": e.alien.Id})

	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	se := &core.ServeEvent{App: app, Router: r}
	if err := app.OnServe().Trigger(se, func(*core.ServeEvent) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if e.handler, err = r.BuildMux(); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) save(collection string, data map[string]any) *core.Record {
	e.t.Helper()
	c, err := e.app.FindCollectionByNameOrId(collection)
	if err != nil {
		e.t.Fatal(err)
	}
	r := core.NewRecord(c)
	r.Load(data)
	if err := e.app.Save(r); err != nil {
		e.t.Fatalf("save %s: %v", collection, err)
	}
	return r
}

func (e *env) user(team *core.Record, email, role string) *core.Record {
	return e.save("users", map[string]any{"name": email, "email": email, "teamId": team.Id, "role": role})
}

type response struct {
	*httptest.ResponseRecorder
	json map[string]any
}

func (e *env) do(req *http.Request, actor *core.Record) response {
	e.t.Helper()
	if actor != nil {
		req.Header.Set("X-Test-User", actor.Id)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	res := response{ResponseRecorder: rec}
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		_ = json.Unmarshal(rec.Body.Bytes(), &res.json)
	}
	return res
}

// total returns pagination.total from an attachments.list response.
func (r response) total() any {
	return r.json["pagination"].(map[string]any)["total"]
}

func (e *env) post(path string, body map[string]any, actor *core.Record) response {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	return e.do(req, actor)
}

func (e *env) get(path string, actor *core.Record, headers ...string) response {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	return e.do(req, actor)
}

// upload posts content to files.create with the form fields from
// attachments.create.
func (e *env) upload(form map[string]any, content []byte, actor *core.Record) response {
	e.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range form {
		_ = w.WriteField(k, v.(string))
	}
	fw, _ := w.CreateFormFile("file", "upload.bin")
	_, _ = fw.Write(content)
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/files.create", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return e.do(req, actor)
}

// createAttachment calls attachments.create and fails the test unless it
// succeeds.
func (e *env) createAttachment(body map[string]any, actor *core.Record) (attachment, form map[string]any) {
	e.t.Helper()
	res := e.post("/api/attachments.create", body, actor)
	if res.Code != http.StatusOK {
		e.t.Fatalf("attachments.create: %d %s", res.Code, res.Body)
	}
	data := res.json["data"].(map[string]any)
	return data["attachment"].(map[string]any), data["form"].(map[string]any)
}

func expectStatus(t *testing.T, res response, status int, errID string) {
	t.Helper()
	if res.Code != status {
		t.Fatalf("expected %d, got %d: %s", status, res.Code, res.Body)
	}
	if errID != "" && res.json["error"] != errID {
		t.Fatalf("expected error %q, got %s", errID, res.Body)
	}
}

func TestUploadAndDownload(t *testing.T) {
	e := newEnv(t)
	content := []byte("hello, outline")

	attachment, form := e.createAttachment(map[string]any{
		"name": "notes.txt", "contentType": "text/plain", "size": 100, "documentId": e.doc.Id,
	}, e.owner)

	id := attachment["id"].(string)
	key := form["key"].(string)
	redirectPath := "/api/attachments.redirect?id=" + id
	if want := "uploads/" + e.owner.Id + "/" + id + "/notes.txt"; key != want {
		t.Fatalf("key = %q, want %q", key, want)
	}
	if attachment["url"] != redirectPath {
		t.Fatalf("unexpected url %v", attachment["url"])
	}
	if form["acl"] != "private" || form["sig"] == "" {
		t.Fatalf("unexpected form %v", form)
	}

	// A signature for another key is rejected.
	other := map[string]any{"key": "uploads/x/y/z.txt", "sig": form["sig"]}
	expectStatus(t, e.upload(other, content, nil), http.StatusUnauthorized, "authentication_required")

	// The signed upload needs no session.
	expectStatus(t, e.upload(form, content, nil), http.StatusOK, "")

	// The declared size is corrected to the real one.
	rec, _ := e.app.FindRecordById("attachments", id)
	if rec.GetInt("size") != len(content) {
		t.Fatalf("size = %d, want %d", rec.GetInt("size"), len(content))
	}

	// A second upload to the same key is refused.
	expectStatus(t, e.upload(form, content, nil), http.StatusBadRequest, "validation_error")

	// Private files: workspace members who own it, admins, and signed URLs.
	path := files.URLForKey(key)
	res := e.get(path, e.owner)
	expectStatus(t, res, http.StatusOK, "")
	if res.Body.String() != string(content) {
		t.Fatalf("body = %q", res.Body)
	}
	if res.Header().Get("Content-Type") != "text/plain" || res.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("unexpected headers %v", res.Header())
	}
	if !strings.HasPrefix(res.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("text should download, got %q", res.Header().Get("Content-Disposition"))
	}
	expectStatus(t, e.get(path, e.admin), http.StatusOK, "")
	expectStatus(t, e.get(path, e.colleague), http.StatusForbidden, "authorization_error")
	expectStatus(t, e.get(path, e.alien), http.StatusForbidden, "authorization_error")
	expectStatus(t, e.get(path, nil), http.StatusUnauthorized, "authentication_required")

	// Range requests.
	res = e.get(path, e.owner, "Range", "bytes=0-4")
	expectStatus(t, res, http.StatusPartialContent, "")
	if res.Body.String() != "hello" {
		t.Fatalf("range body = %q", res.Body)
	}

	// attachments.redirect sends workspace members to a signed URL.
	res = e.get(redirectPath, e.colleague)
	expectStatus(t, res, http.StatusFound, "")
	loc, _ := url.Parse(res.Header().Get("Location"))
	if loc.Host != "outline.test" || loc.Path != "/api/files.get" || loc.Query().Get("sig") == "" {
		t.Fatalf("unexpected redirect %q", loc)
	}
	if cc := res.Header().Get("Cache-Control"); cc != "max-age=150, immutable" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	rec, _ = e.app.FindRecordById("attachments", id)
	if rec.GetDateTime("lastAccessedAt").IsZero() {
		t.Fatal("lastAccessedAt was not set")
	}
	expectStatus(t, e.get(redirectPath, e.alien), http.StatusForbidden, "authorization_error")
	expectStatus(t, e.get(redirectPath, nil), http.StatusForbidden, "authorization_error")
	expectStatus(t, e.post("/api/attachments.redirect", map[string]any{"id": id}, e.owner), http.StatusFound, "")

	// The signed URL works without a session.
	res = e.get(loc.RequestURI(), nil)
	expectStatus(t, res, http.StatusOK, "")
	if res.Body.String() != string(content) {
		t.Fatalf("signed body = %q", res.Body)
	}
	// An upload signature cannot be used to download.
	expectStatus(t, e.get("/api/files.get?sig="+url.QueryEscape(form["sig"].(string)), nil),
		http.StatusUnauthorized, "authentication_required")
	expectStatus(t, e.get("/api/files.get?sig=garbage", nil), http.StatusUnauthorized, "authentication_required")
}

func TestUploadRejectsOversizedFiles(t *testing.T) {
	e := newEnv(t)

	// Larger than the preset limit.
	res := e.post("/api/attachments.create", map[string]any{"name": "big.bin", "size": 1001}, e.owner)
	expectStatus(t, res, http.StatusBadRequest, "validation_error")
	if !strings.Contains(res.json["message"].(string), "maximum size is 1000 Bytes") {
		t.Fatalf("unexpected message %v", res.json["message"])
	}
	// Imports have their own limit.
	e.createAttachment(map[string]any{"name": "import.zip", "size": 4000, "preset": "import"}, e.owner)

	// Larger than declared: the attachment is discarded.
	attachment, form := e.createAttachment(map[string]any{"name": "a.bin", "size": 3}, e.owner)
	expectStatus(t, e.upload(form, []byte("four"), nil), http.StatusBadRequest, "validation_error")
	if _, err := e.app.FindRecordById("attachments", attachment["id"].(string)); err == nil {
		t.Fatal("attachment should have been deleted")
	}
}

func TestBodyLimitUsesOutlineErrors(t *testing.T) {
	e := newEnv(t)
	_, form := e.createAttachment(map[string]any{"name": "a.bin", "size": 3}, e.owner)
	res := e.upload(form, make([]byte, 2<<20), nil)
	expectStatus(t, res, http.StatusRequestEntityTooLarge, "payload_too_large")
	if res.json["ok"] != false {
		t.Fatalf("unexpected body %s", res.Body)
	}

	// Without a Content-Length the limit is only hit while reading the form.
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range form {
		_ = w.WriteField(k, v.(string))
	}
	fw, _ := w.CreateFormFile("file", "upload.bin")
	_, _ = fw.Write(make([]byte, 2<<20))
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/files.create", io.MultiReader(&buf))
	req.ContentLength = -1
	req.Header.Set("Content-Type", w.FormDataContentType())
	expectStatus(t, e.do(req, nil), http.StatusRequestEntityTooLarge, "payload_too_large")
}

func TestCreateIsRateLimited(t *testing.T) {
	e := newEnv(t)
	for range 25 {
		res := e.post("/api/attachments.create", map[string]any{"name": "a.txt", "size": 1}, e.owner)
		expectStatus(t, res, http.StatusOK, "")
	}
	expectStatus(t, e.post("/api/attachments.create", map[string]any{"name": "a.txt", "size": 1}, e.owner),
		http.StatusTooManyRequests, "rate_limit_exceeded")
	// Each caller has their own budget. The test's sessions are not real
	// ones, so callers are told apart by address (auth.RateLimitIdentifiers
	// keys real sessions by user).
	b, _ := json.Marshal(map[string]any{"name": "a.txt", "size": 1})
	req := httptest.NewRequest(http.MethodPost, "/api/attachments.create", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "192.0.2.99:1234"
	expectStatus(t, e.do(req, e.colleague), http.StatusOK, "")
}

func TestUnusualFileNames(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"", "...", strings.Repeat("é", 128), strings.Repeat("a", 300)} {
		attachment, form := e.createAttachment(map[string]any{"name": name, "size": 3}, e.owner)
		expectStatus(t, e.upload(form, []byte("abc"), nil), http.StatusOK, "")
		res := e.get(files.URLForKey(form["key"].(string)), e.owner)
		expectStatus(t, res, http.StatusOK, "")
		if res.Body.String() != "abc" {
			t.Fatalf("%q: body = %q", name, res.Body)
		}
		if name == "" && attachment["name"] != "file" {
			t.Fatalf("empty name presented as %v", attachment["name"])
		}
	}
}

func TestIDsAreCanonical(t *testing.T) {
	e := newEnv(t)
	upper := "6F1C7A1E-0000-4000-8000-00000000000A"
	attachment, _ := e.createAttachment(map[string]any{"id": upper, "name": "a", "size": 1, "documentId": strings.ToUpper(e.doc.Id)}, e.owner)
	if attachment["id"] != strings.ToLower(upper) || attachment["documentId"] != e.doc.Id {
		t.Fatalf("ids were not lowercased: %v", attachment)
	}
	expectStatus(t, e.get("/api/attachments.redirect?id="+upper, e.owner), http.StatusFound, "")

	for _, id := range []string{"{6f1c7a1e-0000-4000-8000-000000000001}", "6f1c7a1e000040008000000000000001"} {
		res := e.post("/api/attachments.create", map[string]any{"id": id, "name": "a", "size": 1}, e.owner)
		expectStatus(t, res, http.StatusBadRequest, "validation_error")
	}

	// Record validation failures are the request's fault, not internal errors.
	res := e.post("/api/attachments.create", map[string]any{"name": "a", "size": 1, "contentType": strings.Repeat("a", 300)}, e.owner)
	expectStatus(t, res, http.StatusBadRequest, "validation_error")
}

func TestCreateWithoutSecretKeepsNoRecord(t *testing.T) {
	e := newEnvWith(t, func(c *files.Config) { c.SecretKey = "" })
	res := e.post("/api/attachments.create", map[string]any{"name": "a.txt", "size": 1}, e.owner)
	expectStatus(t, res, http.StatusInternalServerError, "internal_server_error")
	if n := e.countAttachments(); n != 0 {
		t.Fatalf("%d attachments left without a signed upload", n)
	}
}

// TestNonPublicACLsArePrivate covers S3 ACLs other than "private" that kept
// files private in the bucket.
func TestNonPublicACLsArePrivate(t *testing.T) {
	e := newEnvWith(t, func(c *files.Config) { c.DefaultACL = "bucket-owner-full-control" })
	attachment, form := e.createAttachment(map[string]any{"name": "a.txt", "size": 3}, e.owner)
	expectStatus(t, e.upload(form, []byte("abc"), nil), http.StatusOK, "")

	expectStatus(t, e.get(files.URLForKey(form["key"].(string)), nil), http.StatusUnauthorized, "authentication_required")
	expectStatus(t, e.get("/api/attachments.redirect?id="+attachment["id"].(string), nil), http.StatusForbidden, "authorization_error")
	listed := e.post("/api/attachments.list", map[string]any{}, e.owner).json["data"].([]any)
	if url := listed[0].(map[string]any)["url"]; url != "/api/attachments.redirect?id="+attachment["id"].(string) {
		t.Fatalf("private attachments should link to the redirect, got %v", url)
	}
}

// TestSignInSession uses the default actor resolver, which reads the Outline
// session issued by internal/auth.
func TestSignInSession(t *testing.T) {
	e := newEnvWith(t, func(c *files.Config) { c.ResolveActor = nil })

	accounts, _ := e.app.FindCollectionByNameOrId(auth.AccountsCollection)
	account := core.NewRecord(accounts)
	account.SetEmail("owner@acme.test")
	account.SetRandomPassword()
	if err := e.app.Save(account); err != nil {
		t.Fatal(err)
	}
	e.owner.Set("accountId", account.Id)
	if err := e.app.Save(e.owner); err != nil {
		t.Fatal(err)
	}
	token, err := auth.NewSessionToken(account, e.owner.GetString("teamId"), "")
	if err != nil {
		t.Fatal(err)
	}

	b, _ := json.Marshal(map[string]any{"name": "a.txt", "size": 5})
	req := httptest.NewRequest(http.MethodPost, "/api/attachments.create", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	expectStatus(t, e.do(req, nil), http.StatusUnauthorized, "authentication_required")

	req = httptest.NewRequest(http.MethodPost, "/api/attachments.create", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res := e.do(req, nil)
	expectStatus(t, res, http.StatusOK, "")
	if userID := res.json["data"].(map[string]any)["attachment"].(map[string]any)["userId"]; userID != e.owner.Id {
		t.Fatalf("attachment created for %v, want %s", userID, e.owner.Id)
	}

	// A session cookie needs the CSRF token from the cookie set on safe
	// requests, echoed in the X-CSRF-Token header.
	session := &http.Cookie{Name: auth.SessionCookie, Value: token}
	withCookies := func(method, path string, body []byte, cookies ...*http.Cookie) *http.Request {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		return req
	}
	expectStatus(t, e.do(withCookies(http.MethodPost, "/api/attachments.create", b, session), nil), http.StatusForbidden, "csrf_error")

	res = e.do(withCookies(http.MethodGet, "/api/files.get?key=public/x/y/z.txt", nil), nil)
	var csrf *http.Cookie
	for _, c := range res.Result().Cookies() {
		if c.Name == "csrfToken" {
			csrf = c
		}
	}
	if csrf == nil || csrf.HttpOnly {
		t.Fatalf("expected a readable CSRF cookie, got %v", res.Result().Cookies())
	}
	req = withCookies(http.MethodPost, "/api/attachments.create", b, session, csrf)
	expectStatus(t, e.do(req, nil), http.StatusForbidden, "csrf_error")
	req = withCookies(http.MethodPost, "/api/attachments.create", b, session, csrf)
	req.Header.Set("X-CSRF-Token", csrf.Value+"0")
	expectStatus(t, e.do(req, nil), http.StatusForbidden, "csrf_error")
	req = withCookies(http.MethodPost, "/api/attachments.create", b, session, csrf)
	req.Header.Set("X-CSRF-Token", csrf.Value)
	res = e.do(req, nil)
	expectStatus(t, res, http.StatusOK, "")

	// Signed uploads are authorized by the signature, not the cookie, so the
	// web client's upload with cookies needs no token. Session uploads do.
	form := res.json["data"].(map[string]any)["form"].(map[string]any)
	sig := form["sig"]
	delete(form, "sig")
	uploadReq := func() *http.Request {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		for k, v := range form {
			_ = w.WriteField(k, v.(string))
		}
		fw, _ := w.CreateFormFile("file", "a.txt")
		_, _ = fw.Write([]byte("hello"))
		_ = w.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/files.create", &buf)
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.AddCookie(session)
		req.AddCookie(csrf)
		return req
	}
	expectStatus(t, e.do(uploadReq(), nil), http.StatusForbidden, "csrf_error")
	form["sig"] = sig
	expectStatus(t, e.do(uploadReq(), nil), http.StatusOK, "")

	// An invalid session is anonymous rather than an error on optional routes.
	req = httptest.NewRequest(http.MethodGet, "/api/files.get?key=public/x/y/z.txt", nil)
	req.Header.Set("Authorization", "Bearer nope")
	expectStatus(t, e.do(req, nil), http.StatusNotFound, "not_found")
}

func TestSignedDownloadIgnoresCredentials(t *testing.T) {
	e := newEnv(t)
	attachment, form := e.createAttachment(map[string]any{"name": "a.txt", "contentType": "text/plain", "size": 5}, e.owner)
	expectStatus(t, e.upload(form, []byte("hello"), nil), http.StatusOK, "")
	res := e.get("/api/attachments.redirect?id="+attachment["id"].(string), e.owner)
	expectStatus(t, res, http.StatusFound, "")
	loc, _ := url.Parse(res.Header().Get("Location"))

	// An API key whose scope does not cover files.get is ignored on a signed
	// download, as in the Node server, and refused on an unsigned one.
	key := "ol_api_" + strings.Repeat("k", 38)
	e.save("apiKeys", map[string]any{"name": "Docs", "userId": e.owner.Id, "hash": security.SHA256(key), "scope": []string{"documents:read"}})
	expectStatus(t, e.get(loc.RequestURI(), nil, "Authorization", "Bearer "+key), http.StatusOK, "")
	expectStatus(t, e.get(files.URLForKey(form["key"].(string)), nil, "Authorization", "Bearer "+key),
		http.StatusForbidden, "authorization_error")

	// A suspended user is refused too, rather than treated as anonymous.
	e.owner.Set("suspendedAt", time.Now())
	if err := e.app.Save(e.owner); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, e.get(files.URLForKey(form["key"].(string)), nil, "Authorization", "Bearer "+key),
		http.StatusForbidden, "user_suspended")
}

func TestSessionUpload(t *testing.T) {
	e := newEnv(t)
	_, form := e.createAttachment(map[string]any{"name": "a.txt", "size": 5}, e.owner)
	delete(form, "sig")

	expectStatus(t, e.upload(form, []byte("hello"), nil), http.StatusUnauthorized, "authentication_required")
	expectStatus(t, e.upload(form, []byte("hello"), e.colleague), http.StatusForbidden, "authorization_error")
	expectStatus(t, e.upload(form, []byte("hello"), e.owner), http.StatusOK, "")
}

func TestCreateValidation(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		name   string
		body   map[string]any
		actor  *core.Record
		status int
		errID  string
	}{
		{"anonymous", map[string]any{"name": "a", "size": 1}, nil, 401, "authentication_required"},
		{"missing name", map[string]any{"size": 1}, e.owner, 400, "validation_error"},
		{"missing size", map[string]any{"name": "a"}, e.owner, 400, "validation_error"},
		{"bad preset", map[string]any{"name": "a", "size": 1, "preset": "nope"}, e.owner, 400, "validation_error"},
		{"bad avatar type", map[string]any{"name": "a.gif", "size": 1, "preset": "avatar", "contentType": "image/gif"}, e.owner, 400, "validation_error"},
		{"bad emoji type", map[string]any{"name": "a.svg", "size": 1, "preset": "emoji", "contentType": "image/svg+xml"}, e.owner, 400, "validation_error"},
		{"workspace import by member", map[string]any{"name": "a.zip", "size": 1, "preset": "workspaceImport"}, e.owner, 403, "authorization_error"},
		{"other workspace's document", map[string]any{"name": "a", "size": 1, "documentId": e.otherDoc.Id}, e.owner, 403, "authorization_error"},
		{"unknown document", map[string]any{"name": "a", "size": 1, "documentId": "6f1c7a1e-0000-4000-8000-000000000000"}, e.owner, 403, "authorization_error"},
		{"workspace import by admin", map[string]any{"name": "a.zip", "size": 1, "preset": "workspaceImport"}, e.admin, 200, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			expectStatus(t, e.post("/api/attachments.create", c.body, c.actor), c.status, c.errID)
		})
	}

	// Imports expire after a day.
	attachment, _ := e.createAttachment(map[string]any{"name": "a.zip", "size": 1, "preset": "import"}, e.owner)
	rec, _ := e.app.FindRecordById("attachments", attachment["id"].(string))
	if exp := rec.GetDateTime("expiresAt").Time(); exp.Before(time.Now().Add(23*time.Hour)) || exp.After(time.Now().Add(25*time.Hour)) {
		t.Fatalf("unexpected expiresAt %v", exp)
	}
}

func TestPublicAvatar(t *testing.T) {
	e := newEnv(t)
	attachment, form := e.createAttachment(map[string]any{
		"name": "me.png", "size": 4, "preset": "avatar", "contentType": "image/png",
	}, e.owner)
	if form["acl"] != "public-read" {
		t.Fatalf("acl = %v", form["acl"])
	}
	key := form["key"].(string)
	// attachments.create always answers with the redirect URL, like Outline;
	// listings link public attachments straight to storage.
	if attachment["url"] != "/api/attachments.redirect?id="+attachment["id"].(string) {
		t.Fatalf("unexpected url %v", attachment["url"])
	}
	listed := e.post("/api/attachments.list", map[string]any{}, e.owner).json["data"].([]any)
	if url := listed[0].(map[string]any)["url"]; url != files.URLForKey(key) {
		t.Fatalf("public attachments should link to storage, got %v", url)
	}
	// Public-read attachments redirect anonymous visitors too.
	res := e.get("/api/attachments.redirect?id="+attachment["id"].(string), nil)
	expectStatus(t, res, http.StatusFound, "")
	expectStatus(t, e.upload(form, []byte("\x89PNG"), nil), http.StatusOK, "")

	res = e.get(files.URLForKey(key), nil)
	expectStatus(t, res, http.StatusOK, "")
	if !strings.HasPrefix(res.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("images should display inline, got %q", res.Header().Get("Content-Disposition"))
	}
	res = e.get(files.URLForKey(key)+"&download=1", nil)
	if !strings.HasPrefix(res.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("download=1 should force a download, got %q", res.Header().Get("Content-Disposition"))
	}
}

func TestDeleteRemovesFile(t *testing.T) {
	e := newEnv(t)
	attachment, form := e.createAttachment(map[string]any{"name": "a.txt", "size": 5, "documentId": e.doc.Id}, e.owner)
	id, key := attachment["id"].(string), form["key"].(string)
	expectStatus(t, e.upload(form, []byte("hello"), nil), http.StatusOK, "")

	expectStatus(t, e.post("/api/attachments.delete", map[string]any{"id": id}, e.colleague), http.StatusForbidden, "authorization_error")
	expectStatus(t, e.post("/api/attachments.delete", map[string]any{"id": id}, e.alien), http.StatusForbidden, "authorization_error")
	expectStatus(t, e.post("/api/attachments.delete", map[string]any{"id": "nope"}, e.owner), http.StatusBadRequest, "validation_error")

	res := e.post("/api/attachments.delete", map[string]any{"id": id}, e.owner)
	expectStatus(t, res, http.StatusOK, "")
	if res.json["success"] != true || res.json["ok"] != true {
		t.Fatalf("unexpected body %s", res.Body)
	}
	if exists, _ := e.storage.Exists(key); exists {
		t.Fatal("file should have been deleted with its attachment")
	}
	expectStatus(t, e.post("/api/attachments.delete", map[string]any{"id": id}, e.owner), http.StatusNotFound, "not_found")
}

func TestList(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"a.txt", "b.txt"} {
		e.createAttachment(map[string]any{"name": name, "size": 1, "documentId": e.doc.Id}, e.owner)
	}
	e.createAttachment(map[string]any{"name": "c.txt", "size": 1}, e.owner)
	e.createAttachment(map[string]any{"name": "d.txt", "size": 1}, e.colleague)

	res := e.post("/api/attachments.list", map[string]any{}, e.owner)
	expectStatus(t, res, http.StatusOK, "")
	if total := res.total(); total != float64(3) {
		t.Fatalf("total = %v", total)
	}

	res = e.post("/api/attachments.list", map[string]any{"documentId": e.doc.Id, "limit": 1}, e.owner)
	data := res.json["data"].([]any)
	if len(data) != 1 || res.total() != float64(2) {
		t.Fatalf("unexpected page %s", res.Body)
	}

	// Admins can list another member's uploads; members only see their own.
	res = e.post("/api/attachments.list", map[string]any{"userId": e.colleague.Id}, e.admin)
	if n := len(res.json["data"].([]any)); n != 1 {
		t.Fatalf("admin saw %d attachments", n)
	}
	res = e.post("/api/attachments.list", map[string]any{"userId": e.colleague.Id}, e.owner)
	if total := res.total(); total != float64(3) {
		t.Fatalf("member filter should be ignored, total = %v", total)
	}

	// Listing needs read access only, so archived documents still list.
	e.doc.Set("archivedAt", time.Now())
	if err := e.app.Save(e.doc); err != nil {
		t.Fatal(err)
	}
	res = e.post("/api/attachments.list", map[string]any{"documentId": e.doc.Id}, e.owner)
	expectStatus(t, res, http.StatusOK, "")
	if total := res.total(); total != float64(2) {
		t.Fatalf("archived document total = %v", total)
	}
	expectStatus(t, e.post("/api/attachments.list", map[string]any{"documentId": e.otherDoc.Id}, e.owner), http.StatusForbidden, "authorization_error")
	expectStatus(t, e.post("/api/attachments.list", map[string]any{"documentId": "nope"}, e.owner), http.StatusBadRequest, "validation_error")

	// As AttachmentsListSchema: null is refused, and documentId is checked
	// before userId.
	expectStatus(t, e.post("/api/attachments.list", map[string]any{"userId": nil}, e.owner), http.StatusBadRequest, "validation_error")
	res = e.post("/api/attachments.list", map[string]any{"userId": "nope", "documentId": "nope"}, e.owner)
	if msg := res.json["message"]; msg != "documentId: Invalid UUID" {
		t.Fatalf("message %v", msg)
	}
}

func TestDeleteExpiredAttachments(t *testing.T) {
	e := newEnv(t)
	expired, form := e.createAttachment(map[string]any{"name": "old.zip", "size": 3, "preset": "import"}, e.owner)
	expectStatus(t, e.upload(form, []byte("zip"), nil), http.StatusOK, "")
	kept, _ := e.createAttachment(map[string]any{"name": "keep.txt", "size": 3}, e.owner)

	n, err := files.DeleteExpiredAttachments(e.app, time.Now().Add(25*time.Hour), 100)
	if err != nil || n != 1 {
		t.Fatalf("deleted %d, err %v", n, err)
	}
	if _, err := e.app.FindRecordById("attachments", expired["id"].(string)); err == nil {
		t.Fatal("expired attachment should be gone")
	}
	if exists, _ := e.storage.Exists(form["key"].(string)); exists {
		t.Fatal("expired file should be gone")
	}
	if _, err := e.app.FindRecordById("attachments", kept["id"].(string)); err != nil {
		t.Fatal("attachment without expiry should be kept")
	}
}

func TestDeleteAttachment(t *testing.T) {
	e := newEnv(t)
	attachment, form := e.createAttachment(map[string]any{"name": "a.txt", "size": 5}, e.owner)
	id := attachment["id"].(string)
	expectStatus(t, e.upload(form, []byte("hello"), nil), http.StatusOK, "")

	// Another team's id deletes nothing, and a missing attachment is no error.
	if err := files.DeleteAttachment(e.app, files.DeleteAttachmentProps{TeamID: e.alien.GetString("teamId"), AttachmentID: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.FindRecordById("attachments", id); err != nil {
		t.Fatal("expected another team's attachment kept")
	}
	props := files.DeleteAttachmentProps{TeamID: e.owner.GetString("teamId"), AttachmentID: id}

	// An attachment that is the avatar of a user or of the team is kept.
	team, err := e.app.FindRecordById("teams", props.TeamID)
	if err != nil {
		t.Fatal(err)
	}
	user, err := e.app.FindRecordById("users", e.owner.Id)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range []*core.Record{user, team} {
		rec.Set("avatarUrl", "https://docs.example.com"+files.RedirectURL(strings.ToUpper(id)))
		if err := e.app.Save(rec); err != nil {
			t.Fatal(err)
		}
		if err := files.DeleteAttachment(e.app, props); err != nil {
			t.Fatal(err)
		}
		if _, err := e.app.FindRecordById("attachments", id); err != nil {
			t.Fatalf("expected the %s avatar kept", rec.Collection().Name)
		}
		rec.Set("avatarUrl", "")
		if err := e.app.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := files.DeleteAttachment(e.app, props); err != nil {
			t.Fatal(err)
		}
	}
	if exists, _ := e.storage.Exists(form["key"].(string)); exists {
		t.Fatal("expected the file deleted with its attachment")
	}
}

func TestStorage(t *testing.T) {
	e := newEnv(t)
	s := e.storage

	if err := s.StoreReader("public/a/b/c.txt", strings.NewReader("abc"), "text/plain"); err != nil {
		t.Fatal(err)
	}
	if size, err := s.Size("public/a/b/c.txt"); err != nil || size != 3 {
		t.Fatalf("size %d, err %v", size, err)
	}
	if err := s.Move("public/a/b/c.txt", "public/a/b/d.txt"); err != nil {
		t.Fatal(err)
	}
	if exists, _ := s.Exists("public/a/b/c.txt"); exists {
		t.Fatal("source should be gone after move")
	}
	data, err := s.Read("public/a/b/d.txt")
	if err != nil || string(data) != "abc" {
		t.Fatalf("read %q, err %v", data, err)
	}

	// ReadAtMost stops reading at its limit.
	if data, err := s.ReadAtMost(context.Background(), "public/a/b/d.txt", 3); err != nil || string(data) != "abc" {
		t.Fatalf("read %q, err %v", data, err)
	}
	if _, err := s.ReadAtMost(context.Background(), "public/a/b/d.txt", 2); !errors.Is(err, files.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
	if err := s.Delete("public/a/b/missing.txt"); err != nil {
		t.Fatalf("deleting a missing file should succeed: %v", err)
	}

	// A failed read aborts the write and keeps the file already there.
	if err := s.StoreReader("public/a/b/d.txt", io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(errors.New("boom"))), "text/plain"); err == nil {
		t.Fatal("expected the read error")
	}
	if data, _ := s.Read("public/a/b/d.txt"); string(data) != "abc" {
		t.Fatalf("existing file changed to %q", data)
	}
	if err := s.StoreReader("public/a/b/e.txt", iotest.ErrReader(errors.New("boom")), "text/plain"); err == nil {
		t.Fatal("expected the read error")
	}
	if exists, _ := s.Exists("public/a/b/e.txt"); exists {
		t.Fatal("a failed write should leave no file")
	}

	// Files are kept under the prefix in PocketBase's filesystem.
	fs, _ := e.app.NewFilesystem()
	defer fs.Close()
	if exists, _ := fs.Exists("outline/public/a/b/d.txt"); !exists {
		t.Fatal("expected file under the outline/ prefix")
	}

	for _, key := range []string{"", "/etc/passwd", "uploads/../secret", "uploads/./a", "uploads//a", `uploads\a`} {
		if err := s.Store(key, []byte("x")); err == nil {
			t.Errorf("key %q should be rejected", key)
		}
	}

	// files.get refuses traversal keys outright.
	expectStatus(t, e.get("/api/files.get?key=public/../uploads/x", nil), http.StatusBadRequest, "validation_error")
	res := e.get("/api/files.get?key=public/a/b/nothing.txt", nil)
	expectStatus(t, res, http.StatusNotFound, "not_found")
	if cc := res.Header().Get("Cache-Control"); strings.Contains(cc, "immutable") {
		t.Fatalf("a 404 must not be cached as immutable, got %q", cc)
	}
	expectStatus(t, e.get("/api/files.get", nil), http.StatusBadRequest, "validation_error")

	res = e.get("/api/files.get?key=public/a/b/d.txt", nil)
	expectStatus(t, res, http.StatusOK, "")
	if body, _ := io.ReadAll(res.Body); string(body) != "abc" {
		t.Fatalf("body %q", body)
	}

	// Storage errors are not cached as the file: corrupt the local driver's
	// metadata so that opening the file fails with something other than
	// "not found".
	if err := s.Store("public/a/b/broken.png", []byte("x")); err != nil {
		t.Fatal(err)
	}
	attrs := filepath.Join(e.app.DataDir(), "storage", "outline", "public", "a", "b", "broken.png.attrs")
	if err := os.WriteFile(attrs, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = e.get("/api/files.get?key=public/a/b/broken.png", nil)
	expectStatus(t, res, http.StatusInternalServerError, "internal_server_error")
	if cc, ct := res.Header().Get("Cache-Control"), res.Header().Get("Content-Type"); strings.Contains(cc, "immutable") || ct != "application/json" {
		t.Fatalf("error served with Cache-Control %q and Content-Type %q", cc, ct)
	}
}

// TestArchive covers AttachmentHelper.addToArchive's cases ("should stream
// the attachment into the archive", "should not read from storage when the
// signal has already aborted"). Its cases that destroy the storage stream
// when the export is aborted while it opens or streams are
// Storage.CopyContext's context and deferred Close here.
func TestArchive(t *testing.T) {
	e := newEnv(t)
	attachments, err := e.app.FindCachedCollectionByNameOrId("attachments")
	if err != nil {
		t.Fatal(err)
	}
	png := core.NewRecord(attachments)
	png.Set("key", "uploads/u/a/map.png")
	png.Set("contentType", "image/png")
	if err := e.storage.Store(png.GetString("key"), []byte("image-data")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	z := files.NewArchive(context.Background(), &buf, e.storage, e.app.Logger())
	if err := z.Attachment(png, "map.png"); err != nil {
		t.Fatal(err)
	}
	if err := z.File("doc.md", []byte("text"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}

	// Entries are streamed with a data descriptor, which readers that do
	// not read the central directory only accept on deflated entries.
	r, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range r.File {
		if f.Method != zip.Deflate {
			t.Errorf("entry %s has method %d", f.Name, f.Method)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		if want := map[string]string{"map.png": "image-data", "doc.md": "text"}[f.Name]; string(data) != want {
			t.Errorf("entry %s is %q", f.Name, data)
		}
	}

	// A cancelled export stops before reading another attachment.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := files.NewArchive(ctx, io.Discard, e.storage, e.app.Logger()).Attachment(png, "map.png"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
