package documents_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// markdownFile is an upload of the markdown fixture's start.
func markdownFile(name string) testutil.Upload {
	return testutil.Upload{Field: "file", Name: name, ContentType: "text/markdown", Data: []byte("# Heading 1\nThis is a test paragraph")}
}

// importUpload saves an attachment with its file, as attachments.create
// with the documentImport preset leaves it: expiring.
func (f *fixture) importUpload(t *testing.T, id string, expires bool, data []byte) string {
	t.Helper()
	f.storedAttachment(t, id, "notes.md", "text/markdown", data)
	a := f.find(t, "attachments", id)
	if expires {
		a.Set("expiresAt", types.NowDateTime().Add(24*time.Hour))
		if err := f.app.Save(a); err != nil {
			t.Fatal(err)
		}
	}
	return a.GetString("key")
}

func (f *fixture) stored(t *testing.T, key string) bool {
	t.Helper()
	ok, err := files.NewStorage(f.app, testFiles.KeyPrefix).Exists(key)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// These are the #documents.import tests of
// server/routes/api/documents/documents.test.ts. Outline mocks
// DocumentImportTask there; here the import runs with the stub sidecar.

func TestImportRequiresCollectionOrParent(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.member).Post("/api/documents.import", nil).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "body: one of collectionId or parentDocumentId is required" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
}

func TestImportRejectsAttachmentThatIsNotAnImportUpload(t *testing.T) {
	f := setup(t)
	id := "6f1d3c1e-7a51-4c51-9d0a-5f4f3e1c2b10"
	key := f.importUpload(t, id, false, []byte("Hello"))
	res := f.as(t, f.admin).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id, "attachmentId": id}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "Attachment is not an import upload" {
		t.Fatalf("unexpected error %v", res.JSON)
	}

	// The file is not deleted.
	if !f.stored(t, key) {
		t.Fatal("expected the attachment's file to remain")
	}
}

func TestImportRequiresFileOrAttachment(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.member).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "one of attachmentId or file is required" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
}

func TestImportFromDirectUpload(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.member).PostMultipart("/api/documents.import", map[string]string{"collectionId": f.open.Id}, markdownFile("markdown.md")).Expect(t, http.StatusOK)
	data := res.Data()
	if data["title"] != "Heading 1" || data["collectionId"] != f.open.Id || data["publishedAt"] != nil || len(res.JSON["policies"].([]any)) != 1 {
		t.Fatalf("unexpected document %v", res.JSON)
	}

	// The document keeps the text, the imported state and where it came
	// from, and is a draft of the member.
	d := f.find(t, "documents", data["id"].(string))
	var meta map[string]any
	_ = d.UnmarshalJSONField("sourceMetadata", &meta)
	if d.GetString("text") != "This is a test paragraph" || d.GetString("state") == "" || d.GetString("createdById") != f.member.Id ||
		meta["fileName"] != "markdown.md" || meta["mimeType"] != "text/markdown" {
		t.Fatalf("unexpected record %v", d.PublicExport())
	}
	if f.events(t, "documents.create", d.Id) != 1 || f.events(t, "documents.publish", d.Id) != 0 {
		t.Fatal("expected a documents.create event only")
	}
}

func TestImportChildWithParentDocumentPermissionOnly(t *testing.T) {
	f := setup(t)
	parent := f.doc(t, f.closed, f.admin, "Parent", nil)
	f.setStructure(t, f.closed, parent)
	f.as(t, f.admin).Post("/api/documents.add_user", map[string]any{"id": parent.Id, "userId": f.member.Id, "permission": "read_write"}).Expect(t, http.StatusOK)

	res := f.as(t, f.member).PostMultipart("/api/documents.import",
		map[string]string{"collectionId": f.closed.Id, "parentDocumentId": parent.Id}, markdownFile("markdown.md")).Expect(t, http.StatusOK)
	if data := res.Data(); data["collectionId"] != f.closed.Id || data["parentDocumentId"] != parent.Id {
		t.Fatalf("unexpected document %v", data)
	}
}

func TestImportIgnoresCollectionTheUserCannotWriteWithParent(t *testing.T) {
	f := setup(t)
	parent := f.doc(t, f.open, f.member, "Parent", nil)
	f.setStructure(t, f.open, parent)

	res := f.as(t, f.member).PostMultipart("/api/documents.import",
		map[string]string{"collectionId": f.closed.Id, "parentDocumentId": parent.Id, "publish": "true"}, markdownFile("markdown.md")).Expect(t, http.StatusOK)
	data := res.Data()
	if data["collectionId"] != f.open.Id || data["publishedAt"] == nil {
		t.Fatalf("unexpected document %v", data)
	}

	// Published under its parent, with an event.
	if tree := f.tree(t, f.open); len(tree) != 1 || len(tree[0].Children) != 1 || tree[0].Children[0].ID != data["id"] {
		t.Fatalf("unexpected structure %+v", tree)
	}
	if f.events(t, "documents.publish", data["id"].(string)) != 1 {
		t.Fatal("expected a documents.publish event")
	}
}

func TestImportRequiresAuthentication(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, "Doc", nil)
	req := httptest.NewRequest(http.MethodPost, "/api/documents.import", strings.NewReader(`{"id":"`+d.Id+`"}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	f.handler.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", res.Code, res.Body.String())
	}
}

// --- Go only ------------------------------------------------------------------

func TestImportFromImportUpload(t *testing.T) {
	f := setup(t)
	id := "0c6b1d0e-2f4a-4b7e-9c3d-8a1e5f6b7c20"
	key := f.importUpload(t, id, true, []byte("# Notes\nFrom an upload"))

	// Another member cannot import someone else's upload.
	f.as(t, f.member).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id, "attachmentId": id}).Expect(t, http.StatusForbidden)

	existing := f.doc(t, f.open, f.admin, "Existing", nil)
	f.setStructure(t, f.open, existing)

	// Published through documentCreator, silently: the document reads as
	// created, not updated.
	f.slowUpdates(t)
	res := f.as(t, f.admin).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id, "attachmentId": id, "publish": true}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["title"] != "Notes" || data["text"] != "From an upload" || data["publishedAt"] == nil || data["updatedAt"] != data["createdAt"] {
		t.Fatalf("unexpected document %v", data)
	}

	// Published at the top of the collection, as Document.publish's
	// default index is 0.
	if nodes := documents.Structure(f.find(t, "collections", f.open.Id)); len(nodes) != 2 || nodes[0].ID != data["id"] {
		t.Fatalf("unexpected structure %v", nodes)
	}

	// The upload's file is removed, its record stays until it expires.
	if f.stored(t, key) || !f.exists(t, "attachments", id) {
		t.Fatal("expected the upload's file to be removed and its record kept")
	}
}

func TestImportReportsConversionErrors(t *testing.T) {
	f := setup(t)
	id := "4d2e9a7b-1c3f-4e5a-8b6c-9d0e1f2a3b40"
	f.importUpload(t, id, true, []byte("x"))
	f.stub.ImportError = &content.Error{Status: http.StatusBadRequest, ID: "import_error", Message: "File type text/markdown not supported"}

	// The sidecar refusing the file is an invalid request with its message.
	res := f.as(t, f.admin).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id, "attachmentId": id}).Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "invalid_request" || res.JSON["message"] != "File type text/markdown not supported" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
}

func TestImportHidesInternalErrors(t *testing.T) {
	f := setup(t)
	id := "5e3f0b8c-2d4a-4f6b-9c7d-0e1f2a3b4c50"
	key := f.importUpload(t, id, true, []byte("x"))
	f.stub.ImportError = errors.New(`sidecar documents.convertImport: Post "http://127.0.0.1:3002/documents.convertImport": connection refused`)

	// A failure that is not the import's own is an invalid request without
	// its details, and the upload's file is still removed.
	res := f.as(t, f.admin).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id, "attachmentId": id}).Expect(t, http.StatusBadRequest)
	if res.JSON["error"] != "invalid_request" || res.JSON["message"] != "The file could not be imported" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	if f.stored(t, key) {
		t.Fatal("expected the upload's file to be removed")
	}

	// The sidecar refusing the call itself, such as a wrong secret or a
	// route it lacks, is not the import's own failure either.
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound} {
		id := fmt.Sprintf("5e3f0b8c-2d4a-4f6b-9c7d-%012d", status)
		f.importUpload(t, id, true, []byte("x"))
		f.stub.ImportError = &content.Error{Status: status, ID: "authentication_required", Message: "Invalid sidecar secret"}
		res := f.as(t, f.admin).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id, "attachmentId": id}).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "The file could not be imported" {
			t.Fatalf("status %d: unexpected error %v", status, res.JSON)
		}
	}
}

func TestImportRefusesFilesTheSidecarCannotTake(t *testing.T) {
	f := setup(t)
	id := "6a4b1c9d-3e5f-4a7b-8c9d-0e1f2a3b4c60"
	key := f.importUpload(t, id, true, make([]byte, content.MaxImportSize+1))

	// Refused before the file is sent, and the upload's file is removed.
	res := f.as(t, f.admin).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id, "attachmentId": id}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "The selected file was larger than the 37 MB maximum size" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	if f.stored(t, key) {
		t.Fatal("expected the upload's file to be removed")
	}
}

func TestImportPublishValues(t *testing.T) {
	f := setup(t)

	// As DocumentsImportSchema: a boolean, or else whether it is "true".
	for i, tc := range []struct {
		publish   any
		published bool
	}{{true, true}, {"true", true}, {false, false}, {"false", false}, {1, false}, {nil, false}} {
		id := fmt.Sprintf("7a1b2c3d-4e5f-4a6b-8c7d-%012d", i)
		f.importUpload(t, id, true, []byte("# Notes\nText"))
		res := f.as(t, f.admin).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id, "attachmentId": id, "publish": tc.publish}).Expect(t, http.StatusOK)
		if published := res.Data()["publishedAt"] != nil; published != tc.published {
			t.Fatalf("publish %v: published is %v", tc.publish, published)
		}
	}
}

func TestImportMultipartLimits(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	// A multipart request needs a file, within the import limit.
	res := member.PostMultipart("/api/documents.import", map[string]string{"collectionId": f.open.Id}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "Request must include a file parameter" {
		t.Fatalf("unexpected error %v", res.JSON)
	}
	big := testutil.Upload{Field: "file", Name: "big.md", Data: []byte(strings.Repeat("x", int(testFiles.ImportMaxSize)+1))}
	res = member.PostMultipart("/api/documents.import", map[string]string{"collectionId": f.open.Id}, big).Expect(t, http.StatusBadRequest)
	if !strings.HasPrefix(res.JSON["message"].(string), "The selected file was larger than the ") {
		t.Fatalf("unexpected error %v", res.JSON)
	}

	// Any field's file is the upload.
	other := markdownFile("notes.md")
	other.Field = "upload"
	member.PostMultipart("/api/documents.import", map[string]string{"collectionId": f.open.Id}, other).Expect(t, http.StatusOK)

	// The file field is preferred over fields that sort before it.
	extra := testutil.Upload{Field: "attachment", Name: "extra.md", ContentType: "text/markdown", Data: []byte("# Extra\nNot this one")}
	res = member.PostMultipart("/api/documents.import", map[string]string{"collectionId": f.open.Id}, extra, markdownFile("markdown.md")).Expect(t, http.StatusOK)
	if res.Data()["title"] != "Heading 1" {
		t.Fatalf("unexpected document %v", res.Data())
	}
}
