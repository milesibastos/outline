package files_test

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// Ports the attachments.createFromUrl tests of
// server/routes/api/attachments/attachments.test.ts, plus the cases of
// storeFromUrl the Node tests cover through mocks.

var png = []byte("\x89PNG\r\n\x1a\nfake image")

// remote serves png at /image.png, 404s elsewhere, a file of exactly the
// test upload limit (1000 bytes) at /limit.bin, files over it at /large.bin
// and, without a Content-Length, at /large-chunked.bin, and png with a
// malformed content type at /odd-type.
func remote(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/image.png", "/My%20Image.png", "/My Image.png", "/bad%name.png":
			if r.UserAgent() != fetch.UserAgent {
				http.Error(w, "browsers only", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		case "/odd-type":
			w.Header().Set("Content-Type", "image/png; charset=")
			_, _ = w.Write(png)
		case "/limit.bin":
			_, _ = w.Write(bytes.Repeat([]byte("x"), 1000))
		case "/large.bin":
			_, _ = w.Write(bytes.Repeat([]byte("x"), 2000))
		case "/large-chunked.bin":
			// Flushing first sends the body chunked, with no length to check.
			w.(http.Flusher).Flush()
			_, _ = w.Write(bytes.Repeat([]byte("x"), 2000))
		case "/empty":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// localClient is a fetch client that may download from 127.0.0.1, where
// remote serves.
func localClient() *http.Client {
	return fetch.NewClient(fetch.Options{AllowIPAddressList: []string{"127.0.0.1"}, Proxy: http.ProxyURL(nil)})
}

// newFromURLEnv is newEnv with downloads from 127.0.0.1 allowed.
func newFromURLEnv(t *testing.T) *env {
	return newEnvWith(t, func(c *files.Config) { c.FetchClient = localClient() })
}

func (e *env) countAttachments() int {
	e.t.Helper()
	n, err := e.app.CountRecords("attachments")
	if err != nil {
		e.t.Fatal(err)
	}
	return int(n)
}

func TestCreateFromURL(t *testing.T) {
	e := newFromURLEnv(t)
	srv := remote(t)
	id := "4a1d6b52-6f0e-4d5c-9c47-6f1d2c3b4a59"

	res := e.post("/api/attachments.createFromUrl", map[string]any{
		"id": id, "url": srv.URL + "/My%20Image.png?v=2#top", "documentId": e.doc.Id,
	}, e.owner)
	expectStatus(t, res, http.StatusOK, "")

	data := res.json["data"].(map[string]any)
	if data["id"] != id || data["name"] != "My Image.png" || data["contentType"] != "image/png" ||
		data["size"] != float64(len(png)) || data["documentId"] != e.doc.Id ||
		data["url"] != "/api/attachments.redirect?id="+id {
		t.Fatalf("unexpected attachment %v", data)
	}
	rec, err := e.app.FindRecordById("attachments", id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.GetString("userId") != e.owner.Id || rec.GetString("teamId") != e.owner.GetString("teamId") ||
		rec.GetString("acl") != "private" || !rec.GetDateTime("expiresAt").IsZero() {
		t.Fatalf("unexpected record %v", rec)
	}
	stored, err := e.storage.Read(rec.GetString("key"))
	if err != nil || !bytes.Equal(stored, png) {
		t.Fatalf("stored %q, %v", stored, err)
	}
}

func TestCreateFromDataURL(t *testing.T) {
	e := newFromURLEnv(t)
	// Node's Buffer.from(…, "base64") also accepts missing padding, the
	// URL-safe alphabet, whitespace and an upper case marker.
	for _, url := range []string{
		"data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
		"data:image/png;base64," + base64.RawStdEncoding.EncodeToString(png),
		"data:image/png;base64," + base64.RawURLEncoding.EncodeToString(png),
		"data:image/png;BASE64," + base64.StdEncoding.EncodeToString(png)[:8] + "\n" + base64.StdEncoding.EncodeToString(png)[8:],
	} {
		res := e.post("/api/attachments.createFromUrl", map[string]any{"url": url, "documentId": e.doc.Id}, e.owner)
		expectStatus(t, res, http.StatusOK, "")
		data := res.json["data"].(map[string]any)
		if data["contentType"] != "image/png" || data["size"] != float64(len(png)) {
			t.Fatalf("unexpected attachment %v for %q", data, url)
		}
		rec, err := e.app.FindRecordById("attachments", data["id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if stored, err := e.storage.Read(rec.GetString("key")); err != nil || !bytes.Equal(stored, png) {
			t.Fatalf("stored %q, %v for %q", stored, err, url)
		}
	}
}

// Files of exactly the upload limit are accepted.
func TestCreateFromURLAtTheSizeLimit(t *testing.T) {
	e := newFromURLEnv(t)
	srv := remote(t)
	for _, url := range []string{
		srv.URL + "/limit.bin",
		"data:text/plain;base64," + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), 1000)),
	} {
		res := e.post("/api/attachments.createFromUrl", map[string]any{"url": url, "documentId": e.doc.Id}, e.owner)
		expectStatus(t, res, http.StatusOK, "")
		if data := res.json["data"].(map[string]any); data["size"] != float64(1000) {
			t.Fatalf("unexpected attachment %v for %.40q", data, url)
		}
	}
}

// URLs that WHATWG URL parsing accepts but url.Parse does not, and content
// types the storage would refuse, are downloaded as in the Node server.
func TestCreateFromURLLenientInput(t *testing.T) {
	e := newFromURLEnv(t)
	srv := remote(t)
	for path, want := range map[string]map[string]any{
		"/bad%name.png": {"name": "bad%name.png", "contentType": "image/png"},
		"/odd-type":     {"name": "odd-type", "contentType": "image/png"},
	} {
		res := e.post("/api/attachments.createFromUrl", map[string]any{"url": srv.URL + path, "documentId": e.doc.Id}, e.owner)
		expectStatus(t, res, http.StatusOK, "")
		data := res.json["data"].(map[string]any)
		if data["name"] != want["name"] || data["contentType"] != want["contentType"] || data["size"] != float64(len(png)) {
			t.Fatalf("unexpected attachment %v for %s", data, path)
		}
	}
}

// "should fail and remove the attachment when the download fails"
func TestCreateFromURLRemovesAttachmentWhenDownloadFails(t *testing.T) {
	srv := remote(t)
	blocked := newEnvWith(t, func(c *files.Config) {
		c.FetchClient = fetch.NewClient(fetch.Options{AllowIPAddressList: []string{}, Proxy: http.ProxyURL(nil)})
	})
	// The server's own URL is refused even though its address is allowed and
	// the file is there.
	self := newEnvWith(t, func(c *files.Config) {
		c.URL = srv.URL
		c.FetchClient = fetch.NewClient(fetch.Options{AllowIPAddressList: []string{"127.0.0.1"}, Proxy: http.ProxyURL(nil)})
	})
	cases := []struct {
		name string
		e    *env
		url  string
	}{
		{"missing file", newFromURLEnv(t), srv.URL + "/missing.png"},
		{"empty file", newFromURLEnv(t), srv.URL + "/empty"},
		{"over the size limit", newFromURLEnv(t), srv.URL + "/large.bin"},
		{"over the size limit without a length", newFromURLEnv(t), srv.URL + "/large-chunked.bin"},
		{"data URL over the size limit", newFromURLEnv(t), "data:text/plain;base64," + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), 2000))},
		{"private address", blocked, srv.URL + "/image.png"},
		{"this server", self, srv.URL + "/image.png"},
		{"this server with a stray percent", self, srv.URL + "/bad%name.png"},
		{"relative path", newFromURLEnv(t), "/api/files.get?key=x"},
		{"not a URL", newFromURLEnv(t), "nope"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := "0b5f3c2e-8d1a-4e6b-a7c9-1f2e3d4c5b6a"
			res := c.e.post("/api/attachments.createFromUrl", map[string]any{"id": id, "url": c.url, "documentId": c.e.doc.Id}, c.e.owner)
			expectStatus(t, res, http.StatusBadRequest, "invalid_request")
			if res.json["message"] != "Failed to upload file from URL" {
				t.Fatalf("message = %v", res.json["message"])
			}
			if n := c.e.countAttachments(); n != 0 {
				t.Fatalf("%d attachments left", n)
			}
		})
	}
}

func TestCreateFromURLValidation(t *testing.T) {
	e := newFromURLEnv(t)
	srv := remote(t)
	url := srv.URL + "/image.png"
	cases := []struct {
		name   string
		body   map[string]any
		actor  *core.Record
		status int
		errID  string
	}{
		{"anonymous", map[string]any{"url": url, "documentId": e.doc.Id}, nil, 401, "authentication_required"},
		{"missing url", map[string]any{"documentId": e.doc.Id}, e.owner, 400, "validation_error"},
		{"missing document", map[string]any{"url": url}, e.owner, 400, "validation_error"},
		{"other preset", map[string]any{"url": url, "documentId": e.doc.Id, "preset": "avatar"}, e.owner, 400, "validation_error"},
		{"bad id", map[string]any{"id": "nope", "url": url, "documentId": e.doc.Id}, e.owner, 400, "validation_error"},
		{"other workspace's document", map[string]any{"url": url, "documentId": e.otherDoc.Id}, e.owner, 403, "authorization_error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			expectStatus(t, e.post("/api/attachments.createFromUrl", c.body, c.actor), c.status, c.errID)
		})
	}
	if n := e.countAttachments(); n != 0 {
		t.Fatalf("%d attachments created", n)
	}

	// An id that is taken is refused without touching the attachment.
	attachment, _ := e.createAttachment(map[string]any{"name": "a.txt", "size": 1, "documentId": e.doc.Id}, e.owner)
	res := e.post("/api/attachments.createFromUrl", map[string]any{"id": attachment["id"], "url": url, "documentId": e.doc.Id}, e.owner)
	expectStatus(t, res, http.StatusBadRequest, "validation_error")
	if n := e.countAttachments(); n != 1 {
		t.Fatalf("%d attachments, want 1", n)
	}
}
