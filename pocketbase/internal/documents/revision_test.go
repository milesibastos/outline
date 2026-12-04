package documents_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// stubState is the stub's collaborative state of a paragraph of text.
func stubState(t *testing.T, text string) string {
	t.Helper()
	data, err := json.Marshal(paragraphs(text))
	if err != nil {
		t.Fatal(err)
	}
	state, _ := (&content.Stub{}).ProsemirrorToState(t.Context(), data)
	return state
}

// revision creates a revision of d by user, as Revision.createFromDocument
// does, with extra columns.
func (f *fixture) revision(t *testing.T, d, user *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{
		"documentId": d.Id,
		"userId":     user.Id,
		"title":      d.GetString("title"),
		"text":       d.GetString("text"),
		"content":    d.GetString("content"),
		"icon":       d.GetString("icon"),
		"color":      d.GetString("color"),
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "revisions", data)
}

// edit changes the stored document's columns, as an edit would.
func (f *fixture) edit(t *testing.T, id string, changes map[string]any) {
	t.Helper()
	d := f.find(t, "documents", id)
	for k, v := range changes {
		d.Set(k, v)
	}
	if err := f.app.Save(d); err != nil {
		t.Fatal(err)
	}
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

// stateText is the text of the stub's state.
func stateText(t *testing.T, state string) string {
	t.Helper()
	stub := &content.Stub{}
	data, err := stub.StateToProsemirror(t.Context(), state)
	if err != nil {
		t.Fatal(err)
	}
	text, err := stub.ProsemirrorToPlainText(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// Ports of documents.restore's revision tests in documents.test.ts.
func TestRestoreRevision(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	d := f.doc(t, f.open, f.member, "Original", map[string]any{"content": paragraphs("original"), "text": "original", "icon": "🎉", "color": "#FF0000"})
	rev := f.revision(t, d, f.member, nil)
	f.edit(t, d.Id, map[string]any{"content": paragraphs("updated"), "text": "updated", "title": "Updated", "icon": "", "color": ""})

	// should restore the document to a previous version
	data := member.Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": rev.Id}).Expect(t, http.StatusOK).Data()
	if data["id"] != d.Id || data["title"] != "Original" || data["text"] != "original" {
		t.Fatalf("unexpected document %v", data)
	}
	restored := f.find(t, "documents", d.Id)
	if !sameJSON(t, restored.GetString("content"), rev.GetString("content")) || restored.GetString("text") != "original" ||
		restored.GetString("icon") != "🎉" || restored.GetString("color") != "#FF0000" {
		t.Fatalf("expected the revision restored, got %v", restored.FieldsData())
	}
	if f.events(t, "documents.restore", d.Id) != 1 {
		t.Fatal("expected a documents.restore event")
	}

	// A document without collaborative state gets none, and no editor
	// reloads.
	if restored.GetString("state") != "" || len(f.stub.Reloaded) != 0 {
		t.Fatalf("unexpected state %q or reloads %v", restored.GetString("state"), f.stub.Reloaded)
	}

	// An old revision without content restores its text.
	old := f.revision(t, d, f.member, map[string]any{"content": nil, "text": "old text"})
	member.Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": old.Id}).Expect(t, http.StatusOK)
	if text := f.find(t, "documents", d.Id).GetString("text"); text != "old text" {
		t.Fatalf("expected the revision's text, got %q", text)
	}

	// should fail with not found for a revision that does not exist
	member.Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": "00000000-0000-4000-8000-000000000000"}).Expect(t, http.StatusNotFound)

	// A deleted revision does not exist either.
	gone := f.revision(t, d, f.member, map[string]any{"deletedAt": restored.GetString("updatedAt")})
	member.Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": gone.Id}).Expect(t, http.StatusNotFound)

	// should not allow restoring a revision in another document
	another := f.doc(t, f.open, f.member, "Another", nil)
	foreign := f.revision(t, another, f.member, nil)
	member.Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": foreign.Id}).Expect(t, http.StatusForbidden)

	// should require authorization: users who cannot update the document,
	// in the workspace or another one.
	outsider := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "outsider@other.test", "admin")
	for _, user := range []*core.Record{f.viewer, outsider} {
		f.as(t, user).Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": rev.Id}).Expect(t, http.StatusForbidden)
	}
	if f.events(t, "documents.restore", d.Id) != 2 {
		t.Fatal("expected no documents.restore event for refused restores")
	}
}

// A document given by its slug is restored, and is known by its id.
func TestRestoreRevisionBySlug(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, "Original", map[string]any{"content": paragraphs("original"), "text": "original"})
	rev := f.revision(t, d, f.member, nil)
	f.edit(t, d.Id, map[string]any{"content": paragraphs("updated"), "text": "updated", "title": "Updated"})

	slug := "updated-" + d.GetString("urlId")
	data := f.as(t, f.member).Post("/api/documents.restore", map[string]any{"id": slug, "revisionId": rev.Id}).Expect(t, http.StatusOK).Data()
	if data["id"] != d.Id || data["title"] != "Original" {
		t.Fatalf("unexpected document %v", data)
	}
	if f.events(t, "documents.restore", d.Id) != 1 {
		t.Fatal("expected a documents.restore event of the document's id")
	}
}

// blockTypes is the types of the top-level nodes of content.
func blockTypes(t *testing.T, data string) []string {
	t.Helper()
	var doc struct {
		Content []struct {
			Type string `json:"type"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(data), &doc); err != nil {
		t.Fatal(err)
	}
	types := make([]string, len(doc.Content))
	for i, n := range doc.Content {
		types[i] = n.Type
	}
	return types
}

// The content and state restored from a revision end with the paragraph
// the editor adds after a list.
func TestRestoreRevisionTrailingParagraph(t *testing.T) {
	f := setup(t)
	item := map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "item"}}}
	list := map[string]any{"type": "doc", "content": []any{map[string]any{
		"type":    "bullet_list",
		"content": []any{map[string]any{"type": "list_item", "content": []any{item}}},
	}}}
	d := f.doc(t, f.open, f.member, "Doc", map[string]any{"content": list, "text": "item"})
	rev := f.revision(t, d, f.member, nil)
	f.edit(t, d.Id, map[string]any{"content": paragraphs("updated"), "text": "updated", "state": stubState(t, "updated")})

	f.as(t, f.member).Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": rev.Id}).Expect(t, http.StatusOK)
	restored := f.find(t, "documents", d.Id)
	state, err := (&content.Stub{}).StateToProsemirror(t.Context(), restored.GetString("state"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"bullet_list", "paragraph"}
	for name, data := range map[string]string{"content": restored.GetString("content"), "state": string(state)} {
		if got := blockTypes(t, data); !slices.Equal(got, want) {
			t.Fatalf("expected the %s to end with a paragraph, got %v", name, got)
		}
	}
}

// should not change the collection when restoring a revision
func TestRestoreRevisionKeepsCollection(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, "Doc", nil)
	f.setStructure(t, f.open, d)
	rev := f.revision(t, d, f.member, nil)
	another := f.as(t, f.member).Post("/api/collections.create", map[string]any{"name": "Another"}).Expect(t, http.StatusOK).Data()

	f.as(t, f.member).Post("/api/documents.restore", map[string]any{"id": d.Id, "collectionId": another["id"], "revisionId": rev.Id}).Expect(t, http.StatusOK)
	if c := f.find(t, "documents", d.Id).GetString("outlineCollectionId"); c != f.open.Id {
		t.Fatalf("expected the document to stay in its collection, got %s", c)
	}
	if !slices.Contains(ids(f.tree(t, f.open)), d.Id) {
		t.Fatal("expected the document to stay in the structure")
	}
}

// should restore the collaborative state to a previous version, and
// should restore a revision when the collaboration server cannot be
// notified.
func TestRestoreRevisionState(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	d := f.doc(t, f.open, f.member, "Doc", map[string]any{"content": paragraphs("original"), "text": "original"})
	rev := f.revision(t, d, f.member, nil)
	updated := map[string]any{"content": paragraphs("updated"), "state": stubState(t, "updated")}
	f.edit(t, d.Id, updated)

	member.Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": rev.Id}).Expect(t, http.StatusOK)
	if text := stateText(t, f.find(t, "documents", d.Id).GetString("state")); text != "original" {
		t.Fatalf("expected the state restored, got %q", text)
	}
	if !slices.Equal(f.stub.Reloaded, []string{d.Id}) {
		t.Fatalf("expected the editors to reload, got %v", f.stub.Reloaded)
	}

	f.edit(t, d.Id, updated)
	f.stub.ReloadError = errors.New("collaboration server unavailable")
	member.Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": rev.Id}).Expect(t, http.StatusOK)
	if len(f.stub.Reloaded) != 2 {
		t.Fatalf("expected a second reload, got %v", f.stub.Reloaded)
	}
	if text := stateText(t, f.find(t, "documents", d.Id).GetString("state")); text != "original" {
		t.Fatalf("expected the state restored, got %q", text)
	}
}

// should wait for the collaboration server to create the initial state:
// the restore starts again from a state created while the sidecar
// restored the revision.
func TestRestoreRevisionAfterInitialState(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, "Doc", map[string]any{"content": paragraphs("original"), "text": "original"})
	rev := f.revision(t, d, f.member, nil)
	f.edit(t, d.Id, map[string]any{"content": paragraphs("updated"), "text": "updated"})

	// The collaboration server's first state changes the state alone.
	initial := stubState(t, "updated")
	var states []string
	f.stub.OnRestoreRevision = func(r content.RevisionRestore) {
		states = append(states, r.State)
		if len(states) == 1 {
			if _, err := f.app.DB().Update("documents", dbx.Params{"state": initial}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
				t.Error(err)
			}
		}
	}
	f.as(t, f.member).Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": rev.Id}).Expect(t, http.StatusOK)
	if !slices.Equal(states, []string{"", initial}) {
		t.Fatalf("expected a second restore from the new state, got %q", states)
	}
	if text := stateText(t, f.find(t, "documents", d.Id).GetString("state")); text != "original" {
		t.Fatalf("expected the state restored, got %q", text)
	}

	// A document that keeps changing is a conflict.
	attempts := 0
	f.stub.OnRestoreRevision = func(content.RevisionRestore) {
		attempts++
		f.edit(t, d.Id, map[string]any{"text": "changed"})
	}
	f.as(t, f.member).Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": rev.Id}).Expect(t, http.StatusConflict)
	if attempts != 3 {
		t.Fatalf("expected three attempts, got %d", attempts)
	}
}
