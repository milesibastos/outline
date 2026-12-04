package documents_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

// importDoc imports a file the stub converts to doc, and returns the
// imported document's content as its state holds it, before the copy of
// the text replaces the content.
func (f *fixture) importDoc(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	f.stub.ImportContent = data
	res := f.as(t, f.member).PostMultipart("/api/documents.import", map[string]string{"collectionId": f.open.Id}, markdownFile("notes.md")).Expect(t, http.StatusOK)
	id, _ := res.Data()["id"].(string)
	state, err := f.stub.StateToProsemirror(t.Context(), f.find(t, "documents", id).GetString("state"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(state, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func pmDoc(nodes ...any) map[string]any { return map[string]any{"type": "doc", "content": nodes} }

func paragraph(nodes ...any) map[string]any {
	if nodes == nil {
		nodes = []any{}
	}
	return map[string]any{"type": "paragraph", "content": nodes}
}

func image(src, alt string) map[string]any {
	return map[string]any{"type": "image", "attrs": map[string]any{"src": src, "alt": alt}}
}

func linkText(text, href string) map[string]any {
	return map[string]any{"type": "text", "text": text, "marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": href}}}}
}

// roundTrip is doc as JSON decodes it, to compare with imported content.
func roundTrip(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	data, _ := json.Marshal(doc)
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// at follows the path of content indexes from n.
func at(n map[string]any, path ...int) map[string]any {
	for _, i := range path {
		n = n["content"].([]any)[i].(map[string]any)
	}
	return n
}

func attrOf(n map[string]any, key string) string {
	s, _ := n["attrs"].(map[string]any)[key].(string)
	return s
}

func linkHref(n map[string]any) string {
	return attrOf(n["marks"].([]any)[0].(map[string]any), "href")
}

const redirectPrefix = "/api/attachments.redirect?id="

// Ports the replaceImagesWithAttachments tests of
// server/models/helpers/ProseMirrorHelper.test.ts that leave the document
// as it is.
func TestImportLeavesDocumentsWithoutCopyableImages(t *testing.T) {
	f := setup(t)
	for name, doc := range map[string]map[string]any{
		"no images": pmDoc(paragraph(map[string]any{"type": "text", "text": "No images here"})),
		"empty":     pmDoc(paragraph()),
		"invalid URL": pmDoc(
			map[string]any{"type": "heading", "attrs": map[string]any{"level": 1}, "content": []any{map[string]any{"type": "text", "text": "Title"}}},
			paragraph(map[string]any{"type": "text", "text": "Some text"}),
			paragraph(image("not-a-valid-url", "Invalid")),
		),
		"internal URL":           pmDoc(paragraph(image("/api/attachments.redirect?id=existing-id", "Internal"))),
		"this server's URL":      pmDoc(paragraph(image(testFiles.URL+"/images/a.png", "Internal"))),
		"ordinary external link": pmDoc(paragraph(linkText("example", "https://example.com/page"))),
	} {
		if got := f.importDoc(t, doc); !reflect.DeepEqual(got, roundTrip(t, doc)) {
			t.Errorf("%s: expected the document unchanged, got %v", name, got)
		}
	}
	if n := f.count(t, "attachments", dbx.HashExp{"teamId": f.team.Id}); n != 0 {
		t.Fatalf("expected no attachments, got %d", n)
	}
}

// should turn a link pointing at a data URI into an attachment; the
// documentImporter tests check the same for images and embedded files.
func TestImportCopiesDataURLsToAttachments(t *testing.T) {
	f := setup(t)
	got := f.importDoc(t, pmDoc(
		paragraph(image("data:image/png;base64,iVBORw0KGgo=", "a photo")),
		paragraph(linkText("the spec", "data:application/pdf;base64,JVBERi0xLjQK")),
	))

	src, href := attrOf(at(got, 0, 0), "src"), linkHref(at(got, 1, 0))
	if !strings.HasPrefix(src, redirectPrefix) || !strings.HasPrefix(href, redirectPrefix) {
		t.Fatalf("expected attachment URLs, got %q and %q", src, href)
	}
	if attrOf(at(got, 0, 0), "alt") != "a photo" || at(got, 1, 0)["text"] != "the spec" {
		t.Fatalf("expected the rest of the nodes kept, got %v", got)
	}
	for id, want := range map[string]struct{ name, contentType string }{
		strings.TrimPrefix(src, redirectPrefix):  {"a photo", "image/png"},
		strings.TrimPrefix(href, redirectPrefix): {"the spec", "application/pdf"},
	} {
		a := f.find(t, "attachments", id)
		if !strings.HasSuffix(a.GetString("key"), "/"+want.name) || a.GetString("contentType") != want.contentType ||
			a.GetString("userId") != f.member.Id || a.GetString("documentId") != "" || a.GetInt("size") == 0 {
			t.Fatalf("unexpected attachment %v", a.FieldsData())
		}
		if !f.stored(t, a.GetString("key")) {
			t.Fatalf("expected the file of %s stored", want.name)
		}
	}
}

// Remote images are downloaded once per URL; one that fails to download is
// left as it is, with no attachment.
func TestImportCopiesRemoteImages(t *testing.T) {
	// The images are downloaded concurrently, so the count is atomic.
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/cat.png" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n"))
	}))
	defer srv.Close()

	// The default client refuses private addresses such as the test server's.
	previous := testFiles.FetchClient
	testFiles.FetchClient = srv.Client()
	t.Cleanup(func() { testFiles.FetchClient = previous })
	f := setup(t)

	got := f.importDoc(t, pmDoc(
		paragraph(image(srv.URL+"/cat.png", "")),
		paragraph(image(srv.URL+"/cat.png", "again")),
		paragraph(image(srv.URL+"/missing.png", "missing")),
	))
	first, second := attrOf(at(got, 0, 0), "src"), attrOf(at(got, 1, 0), "src")
	if !strings.HasPrefix(first, redirectPrefix) || first != second {
		t.Fatalf("expected one attachment for both images, got %q and %q", first, second)
	}
	if missing := attrOf(at(got, 2, 0), "src"); missing != srv.URL+"/missing.png" {
		t.Fatalf("expected the missing image left, got %q", missing)
	}
	if n := requests.Load(); n != 2 {
		t.Fatalf("expected each URL fetched once, got %d requests", n)
	}
	if n := f.count(t, "attachments", dbx.HashExp{"teamId": f.team.Id}); n != 1 {
		t.Fatalf("expected one attachment, got %d", n)
	}
}

// URLs that WHATWG URL parsing accepts but url.Parse does not, a stray "%"
// and a data: URL wrapped over lines, are copied as in Outline.
func TestImportCopiesURLsURLParseRejects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n"))
	}))
	defer srv.Close()

	// The default client refuses private addresses such as the test server's.
	previous := testFiles.FetchClient
	testFiles.FetchClient = srv.Client()
	t.Cleanup(func() { testFiles.FetchClient = previous })
	f := setup(t)

	got := f.importDoc(t, pmDoc(
		paragraph(image(srv.URL+"/50%off.png", "sale")),
		paragraph(image("data:image/png;base64,iVBORw0K\nGgo=", "wrapped")),
	))
	for i := range 2 {
		if src := attrOf(at(got, i, 0), "src"); !strings.HasPrefix(src, redirectPrefix) {
			t.Fatalf("expected image %d copied, got %q", i, src)
		}
	}
}

// Go-only: the images an import copied are deleted when the import fails
// after the copy, here because the collection is deleted while the text is
// applied. Outline leaves them behind.
func TestImportDeletesCopiedImagesWhenItFails(t *testing.T) {
	f := setup(t)
	data, err := json.Marshal(pmDoc(paragraph(map[string]any{"type": "text", "text": "Photo"}, image("data:image/png;base64,iVBORw0KGgo=", "a photo"))))
	if err != nil {
		t.Fatal(err)
	}
	f.stub.ImportContent = data
	var copied int
	prev := f.stub.OnApplyUpdate
	f.stub.OnApplyUpdate = func(content.Update) {
		copied = f.count(t, "attachments", dbx.HashExp{"teamId": f.team.Id})
		f.setColumns(t, f.open, map[string]any{"deletedAt": types.NowDateTime()})
	}
	t.Cleanup(func() { f.stub.OnApplyUpdate = prev })

	res := f.as(t, f.member).PostMultipart("/api/documents.import", map[string]string{"collectionId": f.open.Id, "publish": "true"}, markdownFile("notes.md"))
	if res.Code == http.StatusOK {
		t.Fatalf("expected the import to fail, got %s", res.Body.String())
	}
	if copied != 1 {
		t.Fatalf("expected the image copied before the failure, got %d copies", copied)
	}
	if n := f.count(t, "attachments", dbx.HashExp{"teamId": f.team.Id}); n != 0 {
		t.Fatalf("expected the copy deleted, got %d attachments", n)
	}
}
