package documents_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const (
	imageID = "0b4f1c1e-0000-4000-8000-0000000000a1"
	fileID  = "0b4f1c1e-0000-4000-8000-0000000000a2"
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

// export calls documents.export with the Accept header.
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

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestExportSingleDocument(t *testing.T) {
	f := setup(t)
	plain := f.doc(t, f.open, f.member, "Plan", map[string]any{"icon": "🗺️", "content": paragraphs("Hello")})

	// Without a format the markdown comes back as JSON, with the emoji icon
	// in the title.
	if got := f.export(t, "", map[string]any{"id": plain.Id}).Expect(t, http.StatusOK).JSON["data"]; got != "# 🗺️ Plan\n\nHello" {
		t.Fatalf("unexpected markdown %q", got)
	}

	// A self-contained document is served as a file.
	res := f.export(t, "text/markdown", map[string]any{"id": plain.Id}).Expect(t, http.StatusOK)
	if res.Header().Get("Content-Type") != "text/markdown" || res.Header().Get("Content-Disposition") != `attachment; filename=plan.md` || res.Body.String() != "# 🗺️ Plan\n\nHello" {
		t.Fatalf("unexpected export %v %q", res.Header(), res.Body.String())
	}
	res = f.export(t, "text/html", map[string]any{"id": plain.Id}).Expect(t, http.StatusOK)
	if res.Header().Get("Content-Type") != "text/html" || !strings.Contains(res.Body.String(), "<h1>Plan</h1>") {
		t.Fatalf("unexpected html %v %q", res.Header(), res.Body.String())
	}

	f.export(t, "application/pdf", map[string]any{"id": plain.Id}).Expect(t, http.StatusPaymentRequired)
	closed := f.doc(t, f.closed, f.admin, "Secret", nil)
	f.export(t, "", map[string]any{"id": closed.Id}).Expect(t, http.StatusForbidden)
}

func TestExportAttachments(t *testing.T) {
	f := setup(t)
	f.storedAttachment(t, imageID, "map.png", "image/png", []byte("png bytes"))
	f.storedAttachment(t, fileID, "notes.pdf", "application/pdf", []byte("pdf bytes"))
	d := f.doc(t, f.open, f.member, "Plan", map[string]any{"content": referencing(imageID, fileID)})

	// HTML inlines the small image and zips the other attachment.
	entries := unzip(t, f.export(t, "text/html", map[string]any{"id": d.Id}).Expect(t, http.StatusOK))
	if got := keys(entries); !slices.Equal(got, []string{"attachments/" + fileID + ".pdf", "plan.html"}) {
		t.Fatalf("unexpected entries %v", got)
	}
	html := entries["plan.html"]
	if !strings.Contains(html, "data:image/png;base64,cG5nIGJ5dGVz") || !strings.Contains(html, "attachments/"+fileID+".pdf") || entries["attachments/"+fileID+".pdf"] != "pdf bytes" {
		t.Fatalf("unexpected html %q", html)
	}

	// Markdown zips every attachment.
	entries = unzip(t, f.export(t, "text/markdown", map[string]any{"id": d.Id}).Expect(t, http.StatusOK))
	if got := keys(entries); !slices.Equal(got, []string{"attachments/" + imageID + ".png", "attachments/" + fileID + ".pdf", "plan.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}

	// A TextBundle keeps the attachments as assets.
	res := f.export(t, "application/x-textbundle", map[string]any{"id": d.Id}).Expect(t, http.StatusOK)
	if res.Header().Get("Content-Disposition") != "attachment; filename=plan.textpack" {
		t.Fatalf("unexpected disposition %q", res.Header().Get("Content-Disposition"))
	}
	entries = unzip(t, res)
	if got := keys(entries); !slices.Equal(got, []string{"plan.textbundle/assets/map.png", "plan.textbundle/assets/notes.pdf", "plan.textbundle/info.json", "plan.textbundle/text.markdown"}) {
		t.Fatalf("unexpected entries %v", got)
	}
	if text := entries["plan.textbundle/text.markdown"]; !strings.Contains(text, "assets/map.png") || strings.Contains(text, "attachments.redirect") {
		t.Fatalf("unexpected text %q", text)
	}
	if info := entries["plan.textbundle/info.json"]; !strings.Contains(info, `"sourceURL": "https://outline.test/doc/plan-`) {
		t.Fatalf("unexpected info %q", info)
	}

	// Signing the attachments' URLs (content.SignAttachmentURLs) needs
	// their files' keys.
	f.export(t, "", map[string]any{"id": d.Id, "signedUrls": 60}).Expect(t, http.StatusOK)
}

func TestExportMissingAttachment(t *testing.T) {
	f := setup(t)
	f.storedAttachment(t, fileID, "gone.pdf", "application/pdf", nil)
	d := f.doc(t, f.open, f.member, "Plan", map[string]any{"content": referencing(fileID)})
	entries := unzip(t, f.export(t, "text/markdown", map[string]any{"id": d.Id}).Expect(t, http.StatusOK))
	if got, ok := entries["attachments/"+fileID+".pdf"]; !ok || got != "" {
		t.Fatalf("expected an empty entry, got %v", entries)
	}
}

func TestExportNested(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, "", nil)
	f.export(t, "", map[string]any{"id": d.Id, "includeChildDocuments": true}).Expect(t, http.StatusBadRequest)
	op := f.export(t, "text/html", map[string]any{"id": d.Id, "includeChildDocuments": true}).Expect(t, http.StatusOK).Data()["fileOperation"].(map[string]any)
	if op["documentId"] != d.Id || op["collectionId"] != nil || op["format"] != "html" || op["name"] != "Untitled" || op["state"] != "creating" {
		t.Fatalf("unexpected file operation %v", op)
	}
	rec := f.find(t, "file_operations", op["id"].(string))
	if !strings.HasSuffix(rec.GetString("key"), "/Untitled-export.html.zip") || rec.GetString("options") != "null" {
		t.Fatalf("unexpected record %v", rec.PublicExport())
	}
	if f.count(t, "events", dbx.HashExp{"name": "fileOperations.create", "modelId": op["id"]}) != 1 {
		t.Fatal("expected a fileOperations.create event")
	}
}
