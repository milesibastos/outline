package content_test

import (
	"slices"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

func TestAttachmentIDs(t *testing.T) {
	const a, b, c = "0b4f1c1e-0000-4000-8000-00000000000a", "0b4f1c1e-0000-4000-8000-00000000000b", "0b4f1c1e-0000-4000-8000-00000000000c"
	doc := content.Data(`{"type":"doc","content":[
		{"type":"paragraph","content":[{"type":"text","text":"x","marks":[{"type":"link","attrs":{"href":"https://x.test/api/attachments.redirect?id=` + "0B4F1C1E-0000-4000-8000-00000000000A" + `"}}]}]},
		{"type":"image","attrs":{"src":"/api/attachments.redirect?id=` + b + `"}},
		{"type":"attachment","attrs":{"href":"/api/attachments.redirect?id=` + c + `"}},
		{"type":"image","attrs":{"src":null}},
		{"type":"paragraph","content":[{"type":"text","text":"y","marks":[{"type":"link","attrs":{"href":1}}]}]},
		{"type":"paragraph","content":[{"type":"text","text":"/api/attachments.redirect?id=` + a + `"}]}
	]}`)
	if got := content.AttachmentIDs(doc); !slices.Equal(got, []string{a, b, c}) {
		t.Fatalf("unexpected attachment ids %v", got)
	}
	if got := content.AttachmentIDs(content.Data("not json")); got != nil {
		t.Fatalf("expected no ids for invalid content, got %v", got)
	}
}
