package collab_test

import (
	"encoding/base64"
	"net/http"
	"slices"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Ports server/commands/documentCollaborativeUpdater.test.ts, with the
// Document model's hooks bound as they are in the server.
func TestDocumentCollaborativeUpdaterNode(t *testing.T) {
	t.Run("updates collaborative fields and leaves other columns untouched", func(t *testing.T) {
		e := newEnv(t)
		stub := &content.Stub{}
		documents.Register(e.app, service.Deps{Content: stub, Collab: stub, Events: e.pub}.WithDefaults(e.app))
		doc := e.document(e.team, e.collection, e.editor)
		doc.Set("editorVersion", "1.0.0")
		if err := e.app.Save(doc); err != nil {
			t.Fatal(err)
		}

		status, data := e.post("collaboration.store", map[string]any{
			"documentId": doc.Id, "stateGeneration": 0,
			"state": base64.StdEncoding.EncodeToString([]byte("state")),
			"content": map[string]any{"type": "doc", "content": []any{map[string]any{
				"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Updated"}},
			}}},
			"collaboratorIds": []string{e.viewer.Id},
			"editorVersion":   "2.0.0",
		}, secret)
		if status != http.StatusOK {
			t.Fatalf("store: %d %v", status, data)
		}

		got := e.reload(doc)
		collaborators, previousTitles := got.GetStringSlice("collaboratorIds"), got.GetStringSlice("previousTitles")
		if got.GetString("title") != "Doc" || len(previousTitles) != 0 || got.GetString("text") != "Hello" {
			t.Errorf("title %q, previous titles %v, text %q", got.GetString("title"), previousTitles, got.GetString("text"))
		}
		if got.GetString("editorVersion") != "2.0.0" || got.GetString("lastModifiedById") != e.viewer.Id {
			t.Errorf("editorVersion %q, lastModifiedById %q", got.GetString("editorVersion"), got.GetString("lastModifiedById"))
		}
		if !slices.Contains(collaborators, e.editor.Id) || !slices.Contains(collaborators, e.viewer.Id) {
			t.Errorf("collaboratorIds %v", collaborators)
		}
		if got.GetInt("revisionCount") != doc.GetInt("revisionCount")+1 {
			t.Errorf("revisionCount %d, want %d", got.GetInt("revisionCount"), doc.GetInt("revisionCount")+1)
		}
		var saved struct {
			Content []struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"content"`
		}
		if err := got.UnmarshalJSONField("content", &saved); err != nil || len(saved.Content) == 0 ||
			len(saved.Content[0].Content) == 0 || saved.Content[0].Content[0].Text != "Updated" {
			t.Errorf("content %s (%v)", got.GetString("content"), err)
		}
		if len(stub.Reloaded) != 0 {
			t.Errorf("collaboration server reloaded %v", stub.Reloaded)
		}
	})
}
