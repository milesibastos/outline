package content_test

import (
	"encoding/json"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

// These tests port the replaceInternalUrls and toJSON tests of
// server/models/helpers/DocumentHelper.test.ts and the removeMarks tests of
// shared/utils/ProsemirrorHelper.test.ts.

func public(t *testing.T, doc string, opts content.PublicOptions) string {
	t.Helper()
	out, err := content.Public(content.Data(doc), opts)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// same fails unless the JSON documents are equal.
func same(t *testing.T, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Fatalf("got  %s\nwant %s", gb, wb)
	}
}

func link(href string) string {
	return `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"link","marks":[{"type":"link","attrs":{"href":"` + href + `","title":null}}]}]}]}`
}

func TestPublicReplacesInternalURLs(t *testing.T) {
	opts := content.PublicOptions{InternalURLBase: "/s/share-123"}
	same(t, public(t, link("/doc/internal-123"), opts), link("/s/share-123/doc/internal-123"))
	same(t, public(t, link("/collection/c-123"), opts), link("/s/share-123/collection/c-123"))

	// Links already in a share, and other links, are kept.
	same(t, public(t, link("/s/share-123/doc/x"), opts), link("/s/share-123/doc/x"))
	same(t, public(t, link("https://example.com/doc/x"), opts), link("https://example.com/doc/x"))

	// A node's own href comes before its marks.
	mention := `{"type":"doc","content":[{"type":"mention","attrs":{"href":"/doc/a"}}]}`
	same(t, public(t, mention, opts), `{"type":"doc","content":[{"type":"mention","attrs":{"href":"/s/share-123/doc/a"}}]}`)
}

func TestPublicRemovesMarks(t *testing.T) {
	opts := content.PublicOptions{RemoveMarks: []string{"comment"}}
	same(t, public(t,
		`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"hello","marks":[{"type":"comment","attrs":{"id":"c1"}},{"type":"bold"}]}]}]}`, opts),
		`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"hello","marks":[{"type":"bold"}]}]}]}`)
	same(t, public(t,
		`{"type":"doc","content":[{"type":"blockquote","content":[{"type":"paragraph","content":[{"type":"text","text":"nested","marks":[{"type":"comment","attrs":{"id":"c1"}}]}]}]}]}`, opts),
		`{"type":"doc","content":[{"type":"blockquote","content":[{"type":"paragraph","content":[{"type":"text","text":"nested"}]}]}]}`)
	same(t, public(t,
		`{"type":"doc","content":[{"type":"image","attrs":{"src":"test.png","marks":[{"type":"comment","attrs":{"id":"c1"}},{"type":"link","attrs":{"href":"url"}}]}}]}`, opts),
		`{"type":"doc","content":[{"type":"image","attrs":{"src":"test.png","marks":[{"type":"link","attrs":{"href":"url"}}]}}]}`)
}

func TestPublicRemovesMarksAndReplacesURLsTogether(t *testing.T) {
	doc := `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"link","marks":[` +
		`{"type":"comment","attrs":{"id":"c1"}},{"type":"link","attrs":{"href":"/doc/internal-123"}}]}]}]}`
	same(t, public(t, doc, content.PublicOptions{RemoveMarks: []string{"comment"}, InternalURLBase: "/s/share-123"}),
		`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"link","marks":[{"type":"link","attrs":{"href":"/s/share-123/doc/internal-123"}}]}]}]}`)
}

func TestPublicSignsAttachmentURLs(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	opts := content.PublicOptions{SignedURLs: map[string]string{id: "https://files.test/signed"}}
	doc := `{"type":"doc","content":[` +
		`{"type":"image","attrs":{"src":"/api/attachments.redirect?id=` + id + `&size=2"}},` +
		`{"type":"attachment","attrs":{"href":"https://outline.test/api/attachments.redirect?id=` + id + `"}},` +
		`{"type":"text","text":"x","marks":[{"type":"link","attrs":{"href":"/api/attachments.redirect?id=` + id + `"}}]},` +
		`{"type":"image","attrs":{"src":"/api/attachments.redirect?id=99999999-2222-4333-8444-555555555555"}}]}`
	same(t, public(t, doc, opts), `{"type":"doc","content":[`+
		`{"type":"image","attrs":{"src":"https://files.test/signed"}},`+
		`{"type":"attachment","attrs":{"href":"https://files.test/signed"}},`+
		`{"type":"text","text":"x","marks":[{"type":"link","attrs":{"href":"https://files.test/signed"}}]},`+
		`{"type":"image","attrs":{"src":"/api/attachments.redirect?id=99999999-2222-4333-8444-555555555555"}}]}`)
}

func TestPublicKeepsNumbers(t *testing.T) {
	doc := `{"type":"doc","content":[{"type":"heading","attrs":{"level":2,"width":1.5e3}}]}`
	same(t, public(t, doc, content.PublicOptions{InternalURLBase: "/s/x"}), doc)
}
