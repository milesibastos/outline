package documents_test

// These tests port the #documents.export tests in
// server/routes/api/documents/documents.test.ts, with the Go server's own
// checks (signed URLs, missing files, PDF) after them.

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const (
	imageID = "0b4f1c1e-0000-4000-8000-0000000000a1"
	fileID  = "0b4f1c1e-0000-4000-8000-0000000000a2"

	// HTMLHelper's limits on inlined images.
	maxInlineImageSize      = 100 * 1024
	maxTotalInlineImageSize = 1024 * 1024
)

// referencing is content whose text and links reference the attachments,
// so that the stub sidecar's output keeps their URLs.
func referencing(ids ...string) map[string]any {
	nodes := []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Intro"}}}}
	for _, id := range ids {
		url := files.RedirectURL(id)
		nodes = append(nodes, map[string]any{"type": "paragraph", "content": []any{map[string]any{
			"type": "text", "text": url,
			"marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": url}}},
		}}})
	}
	return map[string]any{"type": "doc", "content": nodes}
}

// storedAttachment saves an attachment with its file.
func (f *fixture) storedAttachment(t *testing.T, id, name, contentType string, data []byte) {
	t.Helper()
	key := "uploads/" + f.admin.Id + "/" + id + "/" + name
	testutil.Save(t, f.app, "attachments", map[string]any{
		"id": id, "teamId": f.team.Id, "userId": f.admin.Id, "key": key,
		"contentType": contentType, "size": len(data), "acl": "private",
	})
	if data != nil {
		if err := files.NewStorage(f.app, testFiles.KeyPrefix).Store(key, data); err != nil {
			t.Fatal(err)
		}
	}
}

// export calls documents.export as the member with the Accept header.
func (f *fixture) export(t *testing.T, accept string, body map[string]any) testutil.Response {
	t.Helper()
	c := f.as(t, f.member)
	if accept != "" {
		c.Header.Set("Accept", accept)
	}
	return c.Post("/api/documents.export", body)
}

// unzip returns the entries of a zip response.
func unzip(t *testing.T, res testutil.Response) map[string]string {
	t.Helper()
	if ct := res.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("expected a zip, got %q: %s", ct, res.Body.String())
	}
	z, err := zip.NewReader(bytes.NewReader(res.Body.Bytes()), int64(res.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, file := range z.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		out[file.Name] = string(b)
	}
	return out
}

func entryNames(entries map[string]string) []string { return slices.Sorted(maps.Keys(entries)) }

func TestExportNested(t *testing.T) {
	f := setup(t)

	// should create a file operation for a document export with children
	d := f.doc(t, f.open, f.member, "Nested Export", nil)
	op := f.export(t, "text/markdown", map[string]any{"id": d.Id, "includeChildDocuments": true}).Expect(t, http.StatusOK).Data()["fileOperation"].(map[string]any)
	if op["name"] != "Nested Export" || op["state"] != "creating" || op["documentId"] != d.Id || op["collectionId"] != nil {
		t.Fatalf("unexpected file operation %v", op)
	}
	rec := f.find(t, "file_operations", op["id"].(string))
	if rec.GetString("documentId") != d.Id || rec.GetString("teamId") != f.team.Id || rec.GetString("format") != "outline-markdown" || rec.GetString("options") != "null" {
		t.Fatalf("unexpected record %v", rec.PublicExport())
	}
	if !strings.HasSuffix(rec.GetString("key"), "/Nested Export-export.markdown.zip") {
		t.Fatalf("unexpected key %q", rec.GetString("key"))
	}
	if f.count(t, "events", dbx.HashExp{"name": "fileOperations.create", "modelId": op["id"]}) != 1 {
		t.Fatal("expected a fileOperations.create event")
	}

	// A slug finds the document, and the export stores its id.
	op = f.export(t, "text/markdown", map[string]any{"id": "nested-export-" + d.GetString("urlId"), "includeChildDocuments": true}).Expect(t, http.StatusOK).Data()["fileOperation"].(map[string]any)
	if op["documentId"] != d.Id || f.find(t, "file_operations", op["id"].(string)).GetString("documentId") != d.Id {
		t.Fatalf("unexpected file operation %v", op)
	}

	// An untitled document is named as Document.displayTitle, and a nested
	// export needs a format.
	untitled := f.doc(t, f.open, f.member, "", nil)
	f.export(t, "", map[string]any{"id": untitled.Id, "includeChildDocuments": true}).Expect(t, http.StatusBadRequest)
	op = f.export(t, "text/html", map[string]any{"id": untitled.Id, "includeChildDocuments": true}).Expect(t, http.StatusOK).Data()["fileOperation"].(map[string]any)
	if op["name"] != "Untitled" || op["format"] != "html" {
		t.Fatalf("unexpected file operation %v", op)
	}
}

func TestExportMarkdown(t *testing.T) {
	f := setup(t)
	const markdown = "# Plan\n\nHello"

	// should return published document
	published := f.doc(t, f.open, f.member, "Plan", map[string]any{"content": paragraphs("Hello")})
	if got := f.export(t, "", map[string]any{"id": published.Id}).Expect(t, http.StatusOK).JSON["data"]; got != markdown {
		t.Fatalf("unexpected markdown %q", got)
	}

	// should return document text with accept=text/markdown
	res := f.export(t, "text/markdown", map[string]any{"id": published.Id}).Expect(t, http.StatusOK)
	if res.Header().Get("Content-Type") != "text/markdown" || res.Header().Get("Content-Disposition") != `attachment; filename="plan.md"` || res.Body.String() != markdown {
		t.Fatalf("unexpected export %v %q", res.Header(), res.Body.String())
	}

	// should return archived document
	archived := f.doc(t, f.open, f.member, "Plan", map[string]any{"content": paragraphs("Hello"), "archivedAt": types.NowDateTime()})
	if got := f.export(t, "", map[string]any{"id": archived.Id}).Expect(t, http.StatusOK).JSON["data"]; got != markdown {
		t.Fatalf("unexpected markdown %q", got)
	}

	// should return drafts
	draft := f.doc(t, f.open, f.member, "Plan", map[string]any{"content": paragraphs("Hello"), "publishedAt": ""})
	if got := f.export(t, "", map[string]any{"id": draft.Id}).Expect(t, http.StatusOK).JSON["data"]; got != markdown {
		t.Fatalf("unexpected markdown %q", got)
	}

	// An emoji icon goes before the title.
	icon := f.doc(t, f.open, f.member, "Plan", map[string]any{"icon": "🗺️", "content": paragraphs("Hello")})
	if got := f.export(t, "", map[string]any{"id": icon.Id}).Expect(t, http.StatusOK).JSON["data"]; got != "# 🗺️ Plan\n\nHello" {
		t.Fatalf("unexpected markdown %q", got)
	}

	// An untitled document keeps an empty heading, as DocumentHelper.toMarkdown
	// writes one.
	untitled := f.doc(t, f.open, f.member, "", map[string]any{"content": paragraphs("Hello")})
	if got := f.export(t, "", map[string]any{"id": untitled.Id}).Expect(t, http.StatusOK).JSON["data"]; got != "# \n\nHello" {
		t.Fatalf("unexpected markdown %q", got)
	}

	// A deleted document is exported to who can restore it.
	deleted := f.doc(t, f.open, f.member, "Plan", map[string]any{"content": paragraphs("Hello"), "deletedAt": types.NowDateTime(), "deletedById": f.member.Id})
	if got := f.export(t, "", map[string]any{"id": deleted.Id}).Expect(t, http.StatusOK).JSON["data"]; got != markdown {
		t.Fatalf("unexpected markdown %q", got)
	}
	f.as(t, f.viewer).Post("/api/documents.export", map[string]any{"id": deleted.Id}).Expect(t, http.StatusForbidden)

	// HTML without attachments is served as a file too.
	res = f.export(t, "text/html", map[string]any{"id": published.Id}).Expect(t, http.StatusOK)
	if res.Header().Get("Content-Type") != "text/html" || res.Header().Get("Content-Disposition") != `attachment; filename="plan.html"` || !strings.Contains(res.Body.String(), "<h1>Plan</h1>") {
		t.Fatalf("unexpected html %v %q", res.Header(), res.Body.String())
	}
}

func TestExportAuthorization(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, "Plan", nil)

	// should not return published document in collection not a member of
	closed := f.doc(t, f.closed, f.admin, "Secret", nil)
	f.export(t, "", map[string]any{"id": closed.Id}).Expect(t, http.StatusForbidden)

	// should require authorization without token
	req := httptest.NewRequest(http.MethodPost, "/api/documents.export", strings.NewReader(`{"id":"`+d.Id+`"}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	f.handler.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", res.Code, res.Body.String())
	}

	// should require authorization with incorrect token
	outsider := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "outsider@other.test", "member")
	f.as(t, outsider).Post("/api/documents.export", map[string]any{"id": d.Id}).Expect(t, http.StatusForbidden)

	// PDF export is not in the community edition.
	f.export(t, "application/pdf", map[string]any{"id": d.Id}).Expect(t, http.StatusPaymentRequired)

	// As documentLoader: a missing document is not found, and one imported
	// during a trial needs a paid plan.
	f.export(t, "", map[string]any{"id": "0b4f1c1e-0000-4000-8000-00000000dead"}).Expect(t, http.StatusNotFound)
	trial := f.doc(t, f.open, f.member, "Trial", map[string]any{"importId": "00000000-0000-4000-8000-000000000001", "sourceMetadata": map[string]any{"trial": true}})
	f.export(t, "", map[string]any{"id": trial.Id}).Expect(t, http.StatusPaymentRequired)
	f.export(t, "text/markdown", map[string]any{"id": trial.Id, "includeChildDocuments": true}).Expect(t, http.StatusPaymentRequired)
}

// should stream a zip when the document has attachments
func TestExportZip(t *testing.T) {
	f := setup(t)
	f.storedAttachment(t, imageID, "map.png", "image/png", []byte("image-data"))
	d := f.doc(t, f.open, f.member, "Export Test", map[string]any{"content": referencing(imageID)})

	res := f.export(t, "text/markdown", map[string]any{"id": d.Id}).Expect(t, http.StatusOK)
	if got := res.Header().Get("Content-Disposition"); got != `attachment; filename="export-test.zip"` {
		t.Fatalf("unexpected disposition %q", got)
	}
	location := "attachments/" + imageID + ".png"
	entries := unzip(t, res)
	if got := entryNames(entries); !slices.Equal(got, []string{location, "export-test.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}
	md := entries["export-test.md"]
	if entries[location] != "image-data" || !strings.Contains(md, location) || strings.Contains(md, files.RedirectURL(imageID)) {
		t.Fatalf("unexpected entries %v", entries)
	}
}

// should inline small images and stream other attachments for HTML
func TestExportHTMLInlinesSmallImages(t *testing.T) {
	f := setup(t)
	f.storedAttachment(t, imageID, "small.png", "image/png", []byte("small-data"))
	f.storedAttachment(t, fileID, "large.png", "image/png", bytes.Repeat([]byte("l"), maxInlineImageSize+1))
	d := f.doc(t, f.open, f.member, "Export Test", map[string]any{"content": referencing(imageID, fileID)})

	location := "attachments/" + fileID + ".png"
	entries := unzip(t, f.export(t, "text/html", map[string]any{"id": d.Id}).Expect(t, http.StatusOK))
	if got := entryNames(entries); !slices.Equal(got, []string{location, "export-test.html"}) {
		t.Fatalf("unexpected entries %v", got)
	}
	html := entries["export-test.html"]
	if len(entries[location]) != maxInlineImageSize+1 || !strings.Contains(html, base64.StdEncoding.EncodeToString([]byte("small-data"))) ||
		strings.Contains(html, files.RedirectURL(imageID)) || !strings.Contains(html, location) {
		t.Fatalf("unexpected html %q", html)
	}
}

// An inlined image's data URI takes the media type alone, an image with
// a content type that is not one is kept in the zip, and so is an empty
// file, as in HTMLHelper.inlineImage.
func TestExportHTMLInlineChecks(t *testing.T) {
	f := setup(t)
	const oddID, emptyID = "0b4f1c1e-0000-4000-8000-0000000000a3", "0b4f1c1e-0000-4000-8000-0000000000a4"
	f.storedAttachment(t, imageID, "small.png", `image/png; name="small.png"`, []byte("small-data"))
	f.storedAttachment(t, oddID, "odd.png", `image/x" onerror="alert(1)`, []byte("odd-data"))
	f.storedAttachment(t, emptyID, "empty.png", "image/png", []byte{})
	empty := f.find(t, "attachments", emptyID)
	empty.Set("size", 10)
	if err := f.app.Save(empty); err != nil {
		t.Fatal(err)
	}
	d := f.doc(t, f.open, f.member, "Export Test", map[string]any{"content": referencing(imageID, oddID, emptyID)})

	entries := unzip(t, f.export(t, "text/html", map[string]any{"id": d.Id}).Expect(t, http.StatusOK))
	if got := entryNames(entries); !slices.Equal(got, []string{"attachments/" + oddID, "attachments/" + emptyID + ".png", "export-test.html"}) {
		t.Fatalf("unexpected entries %v", got)
	}
	if html := entries["export-test.html"]; !strings.Contains(html, "data:image/png;base64,"+base64.StdEncoding.EncodeToString([]byte("small-data"))) {
		t.Fatalf("unexpected html %q", html)
	}
}

// should stop inlining images at the total size limit for HTML
func TestExportHTMLInlineLimit(t *testing.T) {
	f := setup(t)
	count := maxTotalInlineImageSize/maxInlineImageSize + 1
	ids := make([]string, count)
	for i := range ids {
		ids[i] = "0b4f1c1e-0000-4000-8000-0000000001" + string(rune('a'+i/10)) + string(rune('0'+i%10))
		f.storedAttachment(t, ids[i], "image.png", "image/png", make([]byte, maxInlineImageSize))
	}
	d := f.doc(t, f.open, f.member, "Export Test", map[string]any{"content": referencing(ids...)})

	// The last image does not fit in the limit, so it goes into the zip.
	entries := unzip(t, f.export(t, "text/html", map[string]any{"id": d.Id}).Expect(t, http.StatusOK))
	external := 0
	for name := range entries {
		if strings.HasPrefix(name, "attachments/") {
			external++
		}
	}
	if external != 1 {
		t.Fatalf("expected one attachment in the zip, got %v", entryNames(entries))
	}
}

func TestExportTextBundle(t *testing.T) {
	f := setup(t)

	// should stream a textpack when TextBundle is requested
	f.storedAttachment(t, imageID, "photo.png", "image/png", []byte("image-data"))
	f.storedAttachment(t, fileID, "notes v1.pdf", "application/pdf", []byte("pdf-data"))
	d := f.doc(t, f.open, f.member, "Export Test", map[string]any{"content": referencing(imageID, fileID)})
	res := f.export(t, "application/x-textbundle", map[string]any{"id": d.Id}).Expect(t, http.StatusOK)
	if got := res.Header().Get("Content-Disposition"); got != `attachment; filename="export-test.textpack"` {
		t.Fatalf("unexpected disposition %q", got)
	}
	const bundle = "export-test.textbundle"
	entries := unzip(t, res)
	want := []string{bundle + "/assets/notes v1.pdf", bundle + "/assets/photo.png", bundle + "/info.json", bundle + "/text.markdown"}
	if got := entryNames(entries); !slices.Equal(got, want) {
		t.Fatalf("unexpected entries %v", got)
	}
	text := entries[bundle+"/text.markdown"]
	if entries[bundle+"/assets/photo.png"] != "image-data" || !strings.Contains(text, "assets/photo.png") ||
		!strings.Contains(text, "assets/notes%20v1.pdf") || strings.Contains(text, "attachments.redirect") {
		t.Fatalf("unexpected text %q", text)
	}
	var info map[string]any
	if err := json.Unmarshal([]byte(entries[bundle+"/info.json"]), &info); err != nil {
		t.Fatal(err)
	}
	if info["type"] != "net.daringfireball.markdown" || !strings.HasPrefix(info["sourceURL"].(string), "https://outline.test/doc/export-test-") {
		t.Fatalf("unexpected info %v", info)
	}

	// should stream a textpack when TextBundle is requested for a document
	// with no attachments
	plain := f.doc(t, f.open, f.member, "Plain Export", nil)
	entries = unzip(t, f.export(t, "application/x-textbundle", map[string]any{"id": plain.Id}).Expect(t, http.StatusOK))
	if got := entryNames(entries); !slices.Equal(got, []string{"plain-export.textbundle/info.json", "plain-export.textbundle/text.markdown"}) {
		t.Fatalf("unexpected entries %v", got)
	}
}

// A file missing from storage becomes an empty entry, as in
// AttachmentHelper.addToArchive.
func TestExportMissingAttachment(t *testing.T) {
	f := setup(t)
	f.storedAttachment(t, fileID, "gone.pdf", "application/pdf", nil)
	d := f.doc(t, f.open, f.member, "Plan", map[string]any{"content": referencing(fileID)})
	entries := unzip(t, f.export(t, "text/markdown", map[string]any{"id": d.Id}).Expect(t, http.StatusOK))
	if got, ok := entries["attachments/"+fileID+".pdf"]; !ok || got != "" {
		t.Fatalf("expected an empty entry, got %v", entries)
	}
}

// Signing the attachments' URLs (content.SignAttachmentURLs, unit tested
// in internal/content) needs their files' keys. The stub sidecar writes no
// links, so TestExportMarkdownSignsAttachmentURLs checks the signed URLs.
func TestExportSignedURLs(t *testing.T) {
	f := setup(t)
	f.storedAttachment(t, fileID, "notes.pdf", "application/pdf", []byte("pdf bytes"))
	d := f.doc(t, f.open, f.member, "Plan", map[string]any{"content": referencing(fileID)})
	f.export(t, "", map[string]any{"id": d.Id, "signedUrls": 60}).Expect(t, http.StatusOK)
}
