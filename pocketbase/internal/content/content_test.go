package content

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSidecarClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"authentication_required","message":"no"}`))
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch r.URL.Path {
		case "/markdown.toProsemirror":
			_ = json.NewEncoder(w).Encode(map[string]any{"content": map[string]any{"type": "doc", "md": in["markdown"]}})
		case "/documents.convertImport":
			// The file arrives base64 encoded.
			_ = json.NewEncoder(w).Encode(map[string]any{"content": map[string]any{"type": "doc"}, "title": in["fileName"], "icon": in["data"]})
		case "/documents.convert":
			_ = json.NewEncoder(w).Encode(map[string]any{"content": map[string]any{"type": "doc"}, "title": in["fileName"], "icon": fmt.Sprint(in["extractTitle"], " ", in["transform"], " ", in["data"])})
		case "/documents.serializeImport":
			_ = json.NewEncoder(w).Encode(map[string]any{"text": in["title"], "state": "c3RhdGU="})
		case "/documents.applyUpdate":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"validation_error","message":"findText not found"}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	s := NewSidecar(srv.URL+"/", "s3cret")
	data, err := s.MarkdownToProsemirror(context.Background(), "hi")
	if err != nil || string(data) != `{"md":"hi","type":"doc"}` {
		t.Fatalf("%s %v", data, err)
	}
	if _, err := s.ApplyUpdate(context.Background(), Update{Markdown: "x", EditMode: EditPatch}); !IsValidation(err) {
		t.Fatalf("want validation error, got %v", err)
	}
	converted, err := s.ConvertImport(context.Background(), ImportFile{Data: []byte("hi"), FileName: "a.md", MimeType: "text/markdown"})
	if err != nil || converted.Title != "a.md" || converted.Icon != "aGk=" || string(converted.Content) != `{"type":"doc"}` {
		t.Fatalf("%+v %v", converted, err)
	}
	for opts, want := range map[ConvertOptions]string{
		{ExtractTitle: true}:                     "true <nil> aGk=",
		{ExtractTitle: false, Transform: "slab"}: "false slab aGk=",
	} {
		doc, err := s.ConvertDocument(context.Background(), ImportFile{Data: []byte("hi"), FileName: "b.md", MimeType: "text/markdown"}, opts)
		if err != nil || doc.Title != "b.md" || doc.Icon != want {
			t.Fatalf("%+v: %+v %v", opts, doc, err)
		}
	}
	serialized, err := s.SerializeImport(context.Background(), converted.Content, "Title")
	if err != nil || serialized.Text != "Title" || serialized.State != "c3RhdGU=" {
		t.Fatalf("%+v %v", serialized, err)
	}
	if err := s.Reload(context.Background(), "doc"); err != nil {
		t.Fatal(err)
	}
	if err := NewSidecar(srv.URL, "wrong").Reload(context.Background(), "doc"); err == nil || IsValidation(err) {
		t.Fatalf("want auth error, got %v", err)
	}
}

func TestIsEmpty(t *testing.T) {
	for doc, want := range map[string]bool{
		``:                            true,
		`null`:                        true,
		`{"type":"doc"}`:              true,
		`{"type":"doc","content":[]}`: true,
		`{"type":"doc","content":[{"type":"paragraph"}]}`:                                        true,
		`{"type":"doc","content":[{"type":"paragraph","content":[]}]}`:                           true,
		`{"type":"doc","content":[{"type":"heading","content":[]}]}`:                             false,
		`{"type":"doc","content":[{"type":"paragraph"},{"type":"paragraph"}]}`:                   false,
		`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x"}]}]}`: false,
	} {
		if got := IsEmpty(Data(doc)); got != want {
			t.Errorf("IsEmpty(%s) = %v, want %v", doc, got, want)
		}
	}
}

func TestSidecarImportTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte(`{"content":{"type":"doc"},"title":"t","text":"","state":""}`))
	}))
	defer srv.Close()
	s := NewSidecar(srv.URL, "")
	s.Client.Timeout = 10 * time.Millisecond

	// Other calls keep the client's timeout, an import's calls wait longer.
	if _, err := s.MarkdownToProsemirror(context.Background(), "x"); err == nil {
		t.Fatal("expected a timeout")
	}
	converted, err := s.ConvertImport(context.Background(), ImportFile{FileName: "a.md"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SerializeImport(context.Background(), converted.Content, converted.Title); err != nil {
		t.Fatal(err)
	}
	if s.Client.Timeout != 10*time.Millisecond {
		t.Fatal("expected the client's timeout to be kept")
	}
}
