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

	// A text that is not a string does not hide the other nodes' links.
	loose := content.Data(`{"type":"doc","content":[{"type":"text","text":5},{"type":"image","attrs":{"src":"/api/attachments.redirect?id=` + b + `"}}]}`)
	if got := content.AttachmentIDs(loose); !slices.Equal(got, []string{b}) {
		t.Fatalf("unexpected attachment ids %v", got)
	}
}

func TestImageSources(t *testing.T) {
	doc := content.Data(`{"type":"doc","content":[
		{"type":"paragraph","content":[
			{"type":"text","text":"first","marks":[{"type":"link","attrs":{"href":"https://x.test"}},{"type":"link","attrs":{"href":"data:text/plain;base64,eA=="}}]},
			{"type":"text","text":"spec","marks":[{"type":"bold"},{"type":"link","attrs":{"href":"data:application/pdf;base64,eA=="}}]}
		]},
		{"type":"image","attrs":{"src":"https://x.test/a.png","alt":null}}
	]}`)
	want := []content.ImageSource{
		{URL: "https://x.test/a.png", Name: "image"},
		{URL: "data:application/pdf;base64,eA==", Name: "spec"},
	}

	// Only a node's first link mark counts, as in Outline.
	if got := content.ImageSources(doc); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Ports server/utils/parseImages.test.ts. Go reads the images of the
// ProseMirror data, which the sidecar parses from the Markdown of each case.
func TestImageSourcesParseImages(t *testing.T) {
	image := func(alt string) string {
		return `{"type":"image","attrs":{"src":"/attachments/image.png","alt":"` + alt + `"}}`
	}
	heading := `{"type":"heading","attrs":{"level":1},"content":[{"type":"text","text":"Header"}]}`
	link := func(href string) string {
		return `{"type":"paragraph","content":[{"type":"text","text":"x","marks":[{"type":"link","attrs":{"href":"` + href + `"}}]}]}`
	}
	item := func(inner string) string {
		return `{"type":"bullet_list","content":[{"type":"list_item","content":[` + inner + `]}]}`
	}
	cases := []struct {
		name string
		doc  string
		want []content.ImageSource
	}{
		{"should not return non images", heading, nil},
		{"should return an array of images", heading + `,{"type":"paragraph","content":[` + image("internal") + `]}`,
			[]content.ImageSource{{URL: "/attachments/image.png", Name: "internal"}}},
		{"should return deeply nested images",
			heading + "," + item(`{"type":"paragraph","content":[{"type":"text","text":"one"}]},`+
				item(`{"type":"paragraph","content":[{"type":"text","text":"two"}]},`+
					item(`{"type":"paragraph","content":[{"type":"text","text":"three "},`+image("oh my")+`]}`))),
			[]content.ImageSource{{URL: "/attachments/image.png", Name: "oh my"}}},
		{"should not return non document links", link("http://www.google.com"), nil},
		{"should not return non document relative links", link("/developers"), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := content.ImageSources(content.Data(`{"type":"doc","content":[` + c.doc + `]}`))
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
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

func TestSignTextAttachments(t *testing.T) {
	const id = "0b4f1c1e-0000-4000-8000-0000000000a1"
	const other = "0b4f1c1e-0000-4000-8000-0000000000a2"
	text := `<img src="/api/attachments.redirect?id=` + strings.ToUpper(id) + `"><a href="/api/attachments.redirect?id=` + other + `">`
	if got := content.TextAttachmentIDs(text); !slices.Equal(got, []string{id, other}) {
		t.Fatalf("ids = %v", got)
	}
	want := `<img src="SIGNED"><a href="/api/attachments.redirect?id=` + other + `">`
	if got := content.SignTextAttachments(text, map[string]string{id: "SIGNED"}); got != want {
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
