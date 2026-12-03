package comments_test

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// comments.create and comments.update copy the images of the text to
// attachments of the writer (TextHelper.replaceImagesWithAttachments).
func TestTextImagesCopiedToAttachments(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	const pixel = "data:image/png;base64,iVBORw0KGgo="
	copied := regexp.MustCompile(`"src":"/api/attachments\.redirect\?id=[0-9a-f-]{36}"`)
	expectCopied := func(t *testing.T, data any) {
		t.Helper()
		out, _ := json.Marshal(data)
		if strings.Contains(string(out), pixel) || !copied.Match(out) {
			t.Fatalf("data = %s", out)
		}
	}

	res := member.Post("/api/comments.create", map[string]any{"documentId": f.doc.Id, "text": "look ![pixel](" + pixel + ")"}).Expect(t, http.StatusOK)
	expectCopied(t, res.Data()["data"])
	res = member.Post("/api/comments.update", map[string]any{"id": res.Data()["id"], "text": "again ![pixel](" + pixel + ")"}).Expect(t, http.StatusOK)
	expectCopied(t, res.Data()["data"])
	if n, err := f.app.CountRecords("attachments"); err != nil || n != 2 {
		t.Fatalf("attachments = %d, %v", n, err)
	}
}
