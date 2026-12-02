package documents_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// markdown is the stub's content for text.
func markdown(t *testing.T, text string) content.Data {
	t.Helper()
	data, err := (&content.Stub{}).MarkdownToProsemirror(t.Context(), text)
	if err != nil {
		t.Fatal(err)
	}
	return data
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
	data, err := base64.StdEncoding.DecodeString(state)
	if err != nil {
		t.Fatal(err)
	}
	text, err := (&content.Stub{}).ProsemirrorToPlainText(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// Ports of documents.restore's revision tests in documents.test.ts.
func TestRestoreRevision(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	d := f.doc(t, f.open, f.member, "Original", map[string]any{"content": markdown(t, "original"), "text": "original", "icon": "🎉", "color": "#FF0000"})
	rev := f.revision(t, d, f.member, nil)
	f.edit(t, d.Id, map[string]any{"content": markdown(t, "updated"), "text": "updated", "title": "Updated", "icon": "", "color": ""})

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
	d := f.doc(t, f.open, f.member, "Doc", map[string]any{"content": markdown(t, "original"), "text": "original"})
	rev := f.revision(t, d, f.member, nil)
	updated := markdown(t, "updated")
	f.edit(t, d.Id, map[string]any{"content": updated, "state": base64.StdEncoding.EncodeToString(updated)})

	member.Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": rev.Id}).Expect(t, http.StatusOK)
	if text := stateText(t, f.find(t, "documents", d.Id).GetString("state")); text != "original" {
		t.Fatalf("expected the state restored, got %q", text)
	}
	if !slices.Equal(f.stub.Reloaded, []string{d.Id}) {
		t.Fatalf("expected the editors to reload, got %v", f.stub.Reloaded)
	}

	f.edit(t, d.Id, map[string]any{"content": updated, "state": base64.StdEncoding.EncodeToString(updated)})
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
	d := f.doc(t, f.open, f.member, "Doc", map[string]any{"content": markdown(t, "original"), "text": "original"})
	rev := f.revision(t, d, f.member, nil)
	updated := markdown(t, "updated")
	f.edit(t, d.Id, map[string]any{"content": updated, "text": "updated"})

	// The collaboration server's first state changes the state alone.
	initial := base64.StdEncoding.EncodeToString(updated)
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
	states = nil
	f.stub.OnRestoreRevision = func(content.RevisionRestore) {
		states = append(states, "")
		f.edit(t, d.Id, map[string]any{"text": "changed"})
	}
	f.as(t, f.member).Post("/api/documents.restore", map[string]any{"id": d.Id, "revisionId": rev.Id}).Expect(t, http.StatusConflict)
	if len(states) != 3 {
		t.Fatalf("expected three attempts, got %d", len(states))
	}
}
