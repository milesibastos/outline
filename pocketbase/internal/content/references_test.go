package content_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

func TestRemoveMarks(t *testing.T) {
	doc := content.Data(`{"type":"doc","content":[{"type":"paragraph","content":[
		{"type":"text","text":"a","marks":[{"type":"comment","attrs":{"id":"c1"}}]},
		{"type":"text","text":"b","marks":[{"type":"comment"},{"type":"strong"}]},
		{"type":"image","attrs":{"width":1200,"marks":[{"type":"comment"}]}}
	]}]}`)
	got, err := content.Apply(doc, content.RemoveMarks("comment"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"content":[{"content":[{"text":"a","type":"text"},{"marks":[{"type":"strong"}],"text":"b","type":"text"},{"attrs":{"width":1200},"type":"image"}],"type":"paragraph"}],"type":"doc"}`
	if string(got) != want {
		t.Fatalf("got %s", got)
	}
}

func TestReplaceDocumentReferences(t *testing.T) {
	const id = "9f0a5bd4-1c64-4a2a-8a4c-2b9b9a6c4d11"
	refs := map[string]content.DocumentReference{
		id:           {ID: "new-id", Path: "/doc/copy-NEWURLID01"},
		"OLDURLID01": {ID: "new-id", Path: "/doc/copy-NEWURLID01"},

		// An empty key matches no link.
		"": {ID: "other-id", Path: "/doc/wrong-NEWURLID02"},
	}
	link := func(href, text string) map[string]any {
		return map[string]any{"type": "text", "text": text, "marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": href}}}}
	}
	doc, _ := json.Marshal(map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "mention", "attrs": map[string]any{"type": "document", "modelId": id}},
		map[string]any{"type": "mention", "attrs": map[string]any{"type": "user", "modelId": id}},
		link("/doc/old-title-OLDURLID01#heading", "label"),
		link("https://wiki.test/doc/"+id+"?x=1", "https://wiki.test/doc/"+id+"?x=1"),
		link("/doc/other-OTHERURLID", "kept"),
		link("/doc/"+strings.ToUpper(id), "upper"),
		link("mailto:a@b.test", "kept"),
		link("/doc/notes", "kept"),
	}})
	out, err := content.Apply(doc, content.ReplaceDocumentReferences(refs))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Content []struct {
			Text  string
			Attrs map[string]any
			Marks []struct{ Attrs map[string]any }
		}
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	c := got.Content
	if c[0].Attrs["modelId"] != "new-id" || c[1].Attrs["modelId"] != id {
		t.Fatalf("unexpected mentions %s", out)
	}
	for i, want := range []string{"/doc/copy-NEWURLID01#heading", "https://wiki.test/doc/copy-NEWURLID01?x=1", "/doc/other-OTHERURLID", "/doc/copy-NEWURLID01", "mailto:a@b.test", "/doc/notes"} {
		if href := c[i+2].Marks[0].Attrs["href"]; href != want {
			t.Fatalf("link %d: got %v, want %s", i, href, want)
		}
	}
	if c[2].Text != "label" || c[3].Text != "https://wiki.test/doc/copy-NEWURLID01?x=1" {
		t.Fatalf("unexpected link texts %s", out)
	}
}
