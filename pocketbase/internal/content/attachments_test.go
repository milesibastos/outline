package content_test

import (
	"slices"
	"strings"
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

func TestSignAttachmentURLs(t *testing.T) {
	const id = "0b4f1c1e-0000-4000-8000-0000000000a1"
	const other = "0b4f1c1e-0000-4000-8000-0000000000a2"
	redirect := "/api/attachments.redirect?id=" + id
	data := content.Data(`{"type":"doc","content":[` +
		`{"type":"image","attrs":{"src":"https://outline.test` + redirect + `&size=2","href":"` + redirect + `"}},` +
		`{"type":"attachment","attrs":{"href":"` + redirect + `"}},` +
		`{"type":"attachment","attrs":{"href":"/api/attachments.redirect?id=` + other + `"}},` +
		`{"type":"paragraph","content":[{"type":"text","text":"` + redirect + `","marks":[{"type":"link","attrs":{"href":"` + strings.ToUpper(redirect[:5]) + redirect[5:] + `"}}]}]}]}`)
	got, err := content.Apply(data, content.SignAttachmentURLs(map[string]string{id: "SIGNED"}))
	if err != nil {
		t.Fatal(err)
	}
	// The image's src is signed and its href kept, as in Node; text and
	// attachments that are not in the map are left alone.
	want := `{"content":[` +
		`{"attrs":{"href":"` + redirect + `","src":"SIGNED"},"type":"image"},` +
		`{"attrs":{"href":"SIGNED"},"type":"attachment"},` +
		`{"attrs":{"href":"/api/attachments.redirect?id=` + other + `"},"type":"attachment"},` +
		`{"content":[{"marks":[{"attrs":{"href":"SIGNED"},"type":"link"}],"text":"` + redirect + `","type":"text"}],"type":"paragraph"}],"type":"doc"}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestMarkdownTitle(t *testing.T) {
	for icon, want := range map[string]string{"🗺️": "🗺️ Plan", "": "Plan", "bookmark": "Plan", "face-laugh": "Plan", "0b4f1c1e-0000-4000-8000-0000000000a1": "Plan"} {
		if got := content.MarkdownTitle("Plan", icon); got != want {
			t.Errorf("MarkdownTitle(%q) = %q, want %q", icon, got, want)
		}
	}
}
