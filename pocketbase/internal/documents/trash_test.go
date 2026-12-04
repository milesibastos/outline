package documents_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const (
	uploaded = "0b4f1c1e-0000-4000-8000-000000000001"
	linked   = "0b4f1c1e-0000-4000-8000-000000000002"
	shared   = "0b4f1c1e-0000-4000-8000-000000000003"
)

// linking is ProseMirror content that links to the attachments.
func linking(ids ...string) map[string]any {
	var nodes []any
	for _, id := range ids {
		nodes = append(nodes, map[string]any{"type": "paragraph", "content": []any{map[string]any{
			"type": "text", "text": "file",
			"marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": "/api/attachments.redirect?id=" + id}}},
		}}})
	}
	return map[string]any{"type": "doc", "content": nodes}
}

func (f *fixture) attachment(t *testing.T, id, documentID string) {
	t.Helper()
	testutil.Save(t, f.app, "attachments", map[string]any{"id": id, "teamId": f.team.Id, "userId": f.admin.Id, "documentId": documentID, "key": "uploads/" + id})
}

func (f *fixture) exists(t *testing.T, collection, id string) bool {
	return f.count(t, collection, dbx.HashExp{"id": id}) > 0
}

// deletedAttachments returns the attachments scheduled for deletion.
func (f *fixture) deletedAttachments() []string {
	var ids []string
	for _, p := range f.jobs.Named(files.DeleteAttachmentTask) {
		ids = append(ids, p.(files.DeleteAttachmentProps).AttachmentID)
	}
	slices.Sort(ids)
	return ids
}

func TestPermanentDelete(t *testing.T) {
	f := setup(t)
	now := types.NowDateTime()
	trashed := f.doc(t, f.open, f.member, "Trashed", map[string]any{"deletedAt": now, "content": linking(linked, shared)})
	child := f.doc(t, f.open, f.member, "Child", map[string]any{"parentDocumentId": trashed.Id})
	f.doc(t, f.open, f.member, "Copy", map[string]any{"text": "See /api/attachments.redirect?id=" + shared})
	active := f.doc(t, f.open, f.member, "Active", nil)
	f.attachment(t, uploaded, trashed.Id)
	f.attachment(t, linked, "")
	f.attachment(t, shared, "")
	pin := testutil.Save(t, f.app, "pins", map[string]any{"documentId": trashed.Id, "outlineCollectionId": f.open.Id, "teamId": f.team.Id, "createdById": f.member.Id, "index": "a"})

	// Members and documents outside the trash cannot be deleted for good.
	f.as(t, f.member).Post("/api/documents.delete", map[string]any{"id": trashed.Id, "permanent": true}).Expect(t, http.StatusForbidden)
	admin := f.as(t, f.admin)
	admin.Post("/api/documents.delete", map[string]any{"id": active.Id, "permanent": true}).Expect(t, http.StatusForbidden)

	admin.Post("/api/documents.delete", map[string]any{"id": trashed.Id, "permanent": true}).Expect(t, http.StatusOK)
	if f.exists(t, "documents", trashed.Id) || f.exists(t, "pins", pin.Id) {
		t.Fatal("expected the document and its pin deleted")
	}
	if got := f.find(t, "documents", child.Id).GetString("parentDocumentId"); got != "" {
		t.Fatalf("expected the child detached, got parent %q", got)
	}

	// The attachment another document links to stays.
	if got := f.deletedAttachments(); !slices.Equal(got, []string{uploaded, linked}) {
		t.Fatalf("unexpected attachments scheduled for deletion %v", got)
	}
	if f.events(t, "documents.permanent_delete", trashed.Id) != 1 {
		t.Fatal("expected a documents.permanent_delete event")
	}
}

func TestEmptyTrash(t *testing.T) {
	f := setup(t)
	now := types.NowDateTime()
	open := f.doc(t, f.open, f.member, "Open", map[string]any{"deletedAt": now})
	closed := f.doc(t, f.closed, f.admin, "Closed", map[string]any{"deletedAt": now})
	draft := f.doc(t, nil, f.admin, "Draft", map[string]any{"deletedAt": now, "publishedAt": ""})
	f.doc(t, f.open, f.member, "Member draft", map[string]any{"deletedAt": now, "publishedAt": ""})
	f.doc(t, f.open, f.admin, "Template", map[string]any{"deletedAt": now, "template": true})
	active := f.doc(t, f.open, f.admin, "Active", nil)

	// Templates are not in the trash.
	admin := f.as(t, f.admin)
	if got := titles(admin.Post("/api/documents.deleted", map[string]any{"sort": "title", "direction": "ASC"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Closed", "Draft", "Open"}) {
		t.Fatalf("unexpected trash %v", got)
	}

	f.as(t, f.member).Post("/api/documents.empty_trash", nil).Expect(t, http.StatusForbidden)
	admin.Post("/api/documents.empty_trash", nil).Expect(t, http.StatusOK)

	// Other users' drafts and templates are not in the admin's trash.
	tasks := f.jobs.Named("EmptyTrashTask")
	if len(tasks) != 1 {
		t.Fatalf("expected one EmptyTrashTask, got %v", tasks)
	}
	ids := tasks[0].(documents.EmptyTrashProps).DocumentIDs
	slices.Sort(ids)
	want := []string{open.Id, closed.Id, draft.Id}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("unexpected documents to delete %v, want %v", ids, want)
	}
	if f.count(t, "events", dbx.HashExp{"name": "documents.empty_trash", "teamId": f.team.Id, "actorId": f.admin.Id}) != 1 {
		t.Fatal("expected a documents.empty_trash event")
	}

	// The task deletes only what is still in the trash.
	n, err := documents.PermanentlyDelete(context.Background(), f.app, f.jobs, append(ids, active.Id))
	if err != nil || n != 3 {
		t.Fatalf("expected 3 documents deleted, got %d, %v", n, err)
	}
	if f.exists(t, "documents", open.Id) || !f.exists(t, "documents", active.Id) {
		t.Fatal("expected the trash emptied and the active document kept")
	}
}
