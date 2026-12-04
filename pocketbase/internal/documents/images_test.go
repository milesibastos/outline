package documents_test

import (
	"net/http"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

// pixel is a base64 image, which is copied without a download.
const pixel = "data:image/png;base64,iVBORw0KGgo="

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
	if strings.Contains(text, pixel) || len(content.TextAttachmentIDs(text)) != 1 {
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
	if !strings.Contains(text, remote) || strings.Contains(text, pixel) || len(content.TextAttachmentIDs(text)) != 1 {
		t.Fatalf("text = %q", text)
	}
	if n := f.count(t, "attachments", dbx.HashExp{"userId": f.member.Id}); n != 2 {
		t.Fatalf("attachments = %d", n)
	}

	// A refused update leaves no copy behind, as Node's are rolled back
	// with its transaction.
	for _, c := range []struct {
		body   map[string]any
		status int
	}{
		// updateInsights is authorized before documentUpdater copies.
		{map[string]any{"insightsEnabled": false}, http.StatusForbidden},
		// The text is applied after the copy.
		{map[string]any{"editMode": "patch", "findText": "missing"}, http.StatusBadRequest},
	} {
		c.body["id"], c.body["text"] = data["id"], "![pixel]("+pixel+")"
		member.Post("/api/documents.update", c.body).Expect(t, c.status)
		if n := f.count(t, "attachments", dbx.HashExp{"userId": f.member.Id}); n != 2 {
			t.Fatalf("%v: attachments = %d", c.body, n)
		}
	}
}
