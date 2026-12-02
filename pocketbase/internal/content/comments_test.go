package content

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestSidecarComments(t *testing.T) {
	var got map[string]map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		got[r.URL.Path] = in
		switch r.URL.Path {
		case "/comments.prepare":
			_, _ = w.Write([]byte(`{"data":{"type":"doc"}}`))
		case "/comments.anchor":
			if in["anchorText"] == "missing" {
				_, _ = w.Write([]byte(`{"state":null,"content":null}`))
				return
			}
			_, _ = w.Write([]byte(`{"state":"c3RhdGU=","content":{"type":"doc"}}`))
		case "/documents.commentMarks":
			_, _ = w.Write([]byte(`{"marks":[{"id":"c1","userId":"u1","text":"a"}]}`))
		}
	}))
	defer srv.Close()
	got = map[string]map[string]any{}
	s := NewSidecar(srv.URL, "")
	ctx := context.Background()

	// A null data is sent on, for the sidecar to refuse.
	if _, err := s.PrepareComment(ctx, Data("null"), ""); err != nil {
		t.Fatal(err)
	}
	if in, ok := got["/comments.prepare"]; !ok || in["data"] != nil || len(in) != 1 {
		t.Fatalf("unexpected request %v", in)
	}

	a, err := s.AnchorComment(ctx, CommentAnchor{DocumentSource: DocumentSource{Text: "x"}, CommentID: "c1", UserID: "u1", AnchorText: "x"})
	if err != nil || a.State != "c3RhdGU=" || string(a.Content) != `{"type":"doc"}` {
		t.Fatalf("%v %v", a, err)
	}
	if in := got["/comments.anchor"]; in["text"] != "x" || in["commentId"] != "c1" || in["anchorText"] != "x" {
		t.Fatalf("unexpected request %v", in)
	}
	if a, err := s.AnchorComment(ctx, CommentAnchor{AnchorText: "missing"}); a != nil || err != nil {
		t.Fatalf("expected no anchor, got %v %v", a, err)
	}

	marks, err := s.CommentMarks(ctx, DocumentSource{State: "s"})
	if err != nil || len(marks) != 1 || marks[0] != (CommentMark{ID: "c1", UserID: "u1", Text: "a"}) {
		t.Fatalf("%v %v", marks, err)
	}
}

func TestAnchorText(t *testing.T) {
	marks := []CommentMark{{ID: "a", Text: "anchor "}, {ID: "b", Text: "x"}, {ID: "a", Text: "text"}, {ID: "c"}}
	if text, ok := AnchorText(marks, "a"); !ok || text != "anchor text" {
		t.Fatalf("got %q %v", text, ok)
	}

	// A mark on a node without text still anchors the comment.
	if text, ok := AnchorText(marks, "c"); !ok || text != "" {
		t.Fatalf("got %q %v", text, ok)
	}
	if _, ok := AnchorText(marks, "d"); ok {
		t.Fatal("expected no anchor text")
	}
}

func TestMentions(t *testing.T) {
	data := Data(`{"type":"doc","content":[{"type":"paragraph","content":[
		{"type":"mention","attrs":{"type":"user","id":"m1"}},
		{"type":"mention","attrs":{"type":"group","id":"g1"}},
		{"type":"mention","attrs":{"type":"user","id":"m1"}},
		{"type":"text","text":"hi"}]},
		{"type":"bullet_list","content":[{"type":"list_item","content":[{"type":"paragraph","content":[
		{"type":"mention","attrs":{"type":"user","id":"m2"}}]}]}]}]}`)
	if got := Mentions(data, "user"); !slices.Equal(got, []string{"m1", "m2"}) {
		t.Fatalf("got %v", got)
	}
	if got := Mentions(data, "group"); !slices.Equal(got, []string{"g1"}) {
		t.Fatalf("got %v", got)
	}
}
