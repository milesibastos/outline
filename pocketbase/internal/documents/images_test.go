package documents_test

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
)

// pixel is a base64 image, which is copied without a download.
const pixel = "data:image/png;base64,iVBORw0KGgo="

var attachmentURL = regexp.MustCompile(`/api/attachments\.redirect\?id=[0-9a-f-]{36}`)

// documents.create copies every image of the text to an attachment of the
// writer (TextHelper.replaceImagesWithAttachments), and documents.update
// only its base64 images, as documentUpdater asks.
func TestTextImagesCopiedToAttachments(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	data := member.Post("/api/documents.create", map[string]any{
		"title": "Images", "collectionId": f.open.Id, "text": "![pixel](" + pixel + ")",
	}).Expect(t, http.StatusOK).Data()
	text := f.find(t, "documents", data["id"].(string)).GetString("text")
	if strings.Contains(text, pixel) || !attachmentURL.MatchString(text) {
		t.Fatalf("text = %q", text)
	}
	if n := f.count(t, "attachments", dbx.HashExp{"userId": f.member.Id}); n != 1 {
		t.Fatalf("attachments = %d", n)
	}

	// A remote image would need a download, which documentUpdater skips.
	remote := "https://images.example.invalid/a.png"
	member.Post("/api/documents.update", map[string]any{
		"id": data["id"], "text": "![remote](" + remote + ") ![pixel](" + pixel + ")",
	}).Expect(t, http.StatusOK)
	text = f.find(t, "documents", data["id"].(string)).GetString("text")
	if !strings.Contains(text, remote) || strings.Contains(text, pixel) || len(attachmentURL.FindAllString(text, -1)) != 1 {
		t.Fatalf("text = %q", text)
	}
	if n := f.count(t, "attachments", dbx.HashExp{"userId": f.member.Id}); n != 2 {
		t.Fatalf("attachments = %d", n)
	}
}
