package documents_test

import (
	"encoding/base64"
	"net/http"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/records"
)

func TestCreate(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	// A draft without a collection.
	data := member.Post("/api/documents.create", map[string]any{"title": "Draft", "text": "Hello"}).Expect(t, http.StatusOK).Data()
	if data["title"] != "Draft" || data["text"] != "Hello" || data["publishedAt"] != nil || data["collectionId"] != nil {
		t.Fatalf("unexpected draft %v", data)
	}
	draft := f.find(t, "documents", data["id"].(string))
	if draft.GetInt("version") != 2 || draft.GetString("text") != "Hello" || f.events(t, "documents.create", draft.Id) != 1 {
		t.Fatalf("unexpected stored draft %v", draft.PublicExport())
	}

	// The route makes a line holding only a video URL a link
	// (convertBareUrlsToEmbedMarkdown); other URLs stay.
	const video = "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	data = member.Post("/api/documents.create", map[string]any{"title": "Video", "text": "Watch:\n\n" + video + "\n\nhttps://example.com/page"}).Expect(t, http.StatusOK).Data()
	if want := "Watch:\n\n[" + video + "](" + video + ")\n\nhttps://example.com/page"; data["text"] != want {
		t.Fatalf("text %q, want %q", data["text"], want)
	}

	f.as(t, f.viewer).Post("/api/documents.create", map[string]any{"title": "No"}).Expect(t, http.StatusForbidden)
	f.as(t, f.viewer).Post("/api/documents.create", map[string]any{"collectionId": f.open.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/documents.create", map[string]any{"collectionId": f.closed.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/documents.create", map[string]any{"publish": true}).Expect(t, http.StatusBadRequest)
	member.Post("/api/documents.create", map[string]any{"title": string(make([]byte, 101))}).Expect(t, http.StatusBadRequest)
	member.Post("/api/documents.create", map[string]any{"createdAt": "2999-01-01T00:00:00Z"}).Expect(t, http.StatusBadRequest)

	// Published documents go first, or where index puts them. Owners need
	// manageOwners, which a member of a collection does not have.
	first := f.doc(t, f.open, f.member, "First", nil)
	member.Post("/api/documents.create", map[string]any{"collectionId": f.open.Id, "publish": true, "ownerIds": []string{f.other.Id}}).Expect(t, http.StatusForbidden)
	data = f.as(t, f.admin).Post("/api/documents.create", map[string]any{
		"title": "Published", "collectionId": f.open.Id, "publish": true, "index": 1,
		"createdAt": "2020-01-02T03:04:05Z", "ownerIds": []string{f.other.Id},
	}).Expect(t, http.StatusOK).Data()
	if data["publishedAt"] == nil || data["createdAt"] != "2020-01-02T03:04:05.000Z" {
		t.Fatalf("unexpected published document %v", data)
	}
	id := data["id"].(string)
	if got := ids(f.tree(t, f.open)); !slices.Equal(got, []string{first.Id, id}) {
		t.Fatalf("unexpected structure %v", got)
	}
	if f.events(t, "documents.publish", id) != 1 || f.events(t, "documents.add_owner", id) != 1 || f.events(t, "documents.add_user", id) != 1 {
		t.Fatal("expected publish, add_owner and add_user events")
	}
	// The publish event holds what publishing changed, compared to the
	// stored draft, and no content.
	if changes := f.changes(t, "documents.publish", id); changes["publishedAt"] == nil || changes["teamId"] != nil || changes["title"] != nil {
		t.Fatalf("unexpected publish changes %v", changes)
	}
	if changes := f.changes(t, "documents.create", draft.Id); changes["title"] == nil || changes["text"] != nil || changes["content"] != nil {
		t.Fatalf("unexpected create changes %v", changes)
	}
	m, err := f.app.FindFirstRecordByFilter("user_permissions", "documentId = {:d} && userId = {:u}", dbx.Params{"d": id, "u": f.other.Id})
	if err != nil || m.GetString("permission") != "admin" {
		t.Fatalf("expected the owner to manage the document: %v", err)
	}

	// A child goes into its parent's collection, under the parent.
	data = member.Post("/api/documents.create", map[string]any{"title": "Child", "parentDocumentId": first.Id, "publish": true}).Expect(t, http.StatusOK).Data()
	if data["collectionId"] != f.open.Id || data["parentDocumentId"] != first.Id {
		t.Fatalf("unexpected child %v", data)
	}
	if nodes := f.tree(t, f.open); !slices.Equal(ids(nodes[0].Children), []string{data["id"].(string)}) {
		t.Fatalf("expected the child under its parent: %+v", nodes)
	}

	// A document that is not a template is no template to read
	// (authorize with null).
	member.Post("/api/documents.create", map[string]any{"templateId": first.Id}).Expect(t, http.StatusForbidden)
}

func TestUpdate(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	d := member.Post("/api/documents.create", map[string]any{"title": "Doc", "text": "Hello", "collectionId": f.open.Id, "publish": true}).Expect(t, http.StatusOK).Data()
	id := d["id"].(string)
	revision := int(f.find(t, "documents", id).GetInt("revisionCount"))

	f.as(t, f.viewer).Post("/api/documents.update", map[string]any{"id": id, "title": "No"}).Expect(t, http.StatusForbidden)
	member.Post("/api/documents.update", map[string]any{"id": id, "text": "x", "lastRevision": revision + 1}).Expect(t, http.StatusConflict)
	member.Post("/api/documents.update", map[string]any{"id": id, "editMode": "append"}).Expect(t, http.StatusBadRequest)
	member.Post("/api/documents.update", map[string]any{"id": id, "text": "x", "editMode": "patch"}).Expect(t, http.StatusBadRequest)
	member.Post("/api/documents.update", map[string]any{"id": id, "text": "x", "editMode": "patch", "findText": "missing"}).Expect(t, http.StatusBadRequest)

	data := member.Post("/api/documents.update", map[string]any{
		"id": id, "title": " Renamed ", "text": "World", "append": true, "lastRevision": revision,
		"preferences": map[string]any{"headingPrefix": "numeric"},
	}).Expect(t, http.StatusOK).Data()
	if data["title"] != "Renamed" || data["text"] != "Hello\n\nWorld" {
		t.Fatalf("unexpected update %v", data)
	}
	if got := f.tree(t, f.open)[0]; got.Title != "Renamed" {
		t.Fatalf("expected the structure renamed: %+v", got)
	}
	if f.events(t, "documents.update", id) != 1 || f.find(t, "documents", id).GetString("preferences") != `{"headingPrefix":"numeric"}` {
		t.Fatal("expected an update event and the preferences")
	}
	if changes := f.changes(t, "documents.update", id); changes["title"] != "Renamed" || changes["text"] != nil || changes["content"] != nil {
		t.Fatalf("unexpected update changes %v", changes)
	}
	member.Post("/api/documents.update", map[string]any{"id": id, "ownerIds": []string{f.other.Id}}).Expect(t, http.StatusForbidden)
	// An owner's membership reaches the published descendants.
	child := f.doc(t, f.open, f.member, "Child", map[string]any{"parentDocumentId": id})
	f.as(t, f.admin).Post("/api/documents.update", map[string]any{"id": id, "ownerIds": []string{f.other.Id}}).Expect(t, http.StatusOK)
	if f.events(t, "documents.add_owner", id) != 1 || f.events(t, "documents.add_user", id) != 1 {
		t.Fatal("expected add_owner and add_user events")
	}
	source, err := f.app.FindFirstRecordByFilter("user_permissions", "documentId = {:d} && userId = {:u}", dbx.Params{"d": id, "u": f.other.Id})
	if err != nil {
		t.Fatal(err)
	}
	copied, err := f.app.FindFirstRecordByFilter("user_permissions", "documentId = {:d} && sourceId = {:s}", dbx.Params{"d": child.Id, "s": source.Id})
	if err != nil || copied.GetString("permission") != "admin" {
		t.Fatalf("expected the child to get the owner's membership: %v", err)
	}

	// A document with collaborative state gets new state, and editors
	// reload it.
	doc := f.find(t, "documents", id)
	doc.Set("state", base64.StdEncoding.EncodeToString([]byte(doc.GetString("content"))))
	if err := f.app.Save(doc); err != nil {
		t.Fatal(err)
	}
	member.Post("/api/documents.update", map[string]any{"id": id, "text": "Hello", "editMode": "patch", "findText": "World"}).Expect(t, http.StatusOK)
	state, _ := base64.StdEncoding.DecodeString(f.find(t, "documents", id).GetString("state"))
	if text, _ := (&content.Stub{}).ProsemirrorToPlainText(t.Context(), state); text != "Hello\n\nHello" {
		t.Fatalf("unexpected state %q", text)
	}
	if !slices.Equal(f.stub.Reloaded, []string{id}) {
		t.Fatalf("expected a reload, got %v", f.stub.Reloaded)
	}

	// An unchanged document is not saved.
	before := f.find(t, "documents", id).GetInt("revisionCount")
	member.Post("/api/documents.update", map[string]any{"id": id, "title": "Renamed"}).Expect(t, http.StatusOK)
	if f.find(t, "documents", id).GetInt("revisionCount") != before {
		t.Fatal("expected no save without changes")
	}

	// The reason of an archived document, which only it changes.
	member.Post("/api/documents.update", map[string]any{"id": id, "deprecatedReason": "Old"}).Expect(t, http.StatusForbidden)
	member.Post("/api/documents.archive", map[string]any{"id": id}).Expect(t, http.StatusOK)
	archivedAt := f.find(t, "documents", id).GetString("updatedAt")
	data = member.Post("/api/documents.update", map[string]any{"id": id, "deprecatedReason": "Old"}).Expect(t, http.StatusOK).Data()
	if f.find(t, "documents", id).GetString("deprecatedReason") != "Old" || data["archivedAt"] == nil {
		t.Fatalf("expected the reason saved, got %v", data)
	}
	// The reason is saved silently: the notice still shows the archive time.
	if got := f.find(t, "documents", id).GetString("updatedAt"); got != archivedAt {
		t.Fatalf("expected updatedAt %s kept, got %s", archivedAt, got)
	}

	// zod drops keys the schema does not know, so they leave the update a
	// reason-only one.
	member.Post("/api/documents.update", map[string]any{"id": id, "deprecatedReason": "Older", "foo": "bar"}).Expect(t, http.StatusOK)
	if got := f.find(t, "documents", id).GetString("deprecatedReason"); got != "Older" {
		t.Fatalf("expected the reason saved, got %q", got)
	}
}

func TestSourcedGroupMemberships(t *testing.T) {
	f := setup(t)
	parent := f.doc(t, f.open, f.member, "Parent", nil)
	child := f.doc(t, f.open, f.member, "Child", map[string]any{"parentDocumentId": parent.Id})
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Team", "teamId": f.team.Id, "createdById": f.admin.Id})
	removed := testutil.Save(t, f.app, "groups", map[string]any{"name": "Removed", "teamId": f.team.Id, "createdById": f.admin.Id})
	ctx := reqctx.WithoutEvent(t.Context())
	save := func(data map[string]any) *core.Record {
		rec, err := records.NewIn(f.app, "group_permissions")
		if err != nil {
			t.Fatal(err)
		}
		rec.Load(data)
		if err := f.app.WithContext(ctx).Save(rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	live := func(docID, groupID string) int {
		n, err := f.app.CountRecords("group_permissions", dbx.HashExp{"documentId": docID, "groupId": groupID, "deletedAt": ""})
		if err != nil {
			t.Fatal(err)
		}
		return int(n)
	}

	// A group membership reaches the published child, and a removed one
	// is not copied when a draft is published under the parent.
	source := save(map[string]any{"documentId": parent.Id, "groupId": group.Id, "permission": "read_write", "createdById": f.admin.Id})
	save(map[string]any{"documentId": parent.Id, "groupId": removed.Id, "permission": "read_write", "createdById": f.admin.Id, "deletedAt": types.NowDateTime()})
	if live(child.Id, group.Id) != 1 {
		t.Fatal("expected the child to get the group's membership")
	}
	draft := f.as(t, f.member).Post("/api/documents.create", map[string]any{"title": "Draft", "parentDocumentId": parent.Id}).Expect(t, http.StatusOK).Data()
	draftID := draft["id"].(string)
	f.as(t, f.member).Post("/api/documents.update", map[string]any{"id": draftID, "publish": true}).Expect(t, http.StatusOK)
	if live(draftID, group.Id) != 1 || live(draftID, removed.Id) != 0 {
		t.Fatal("expected only the live group membership copied")
	}

	// Removing the group from the parent removes it from the descendants.
	source.Set("deletedAt", types.NowDateTime())
	if err := f.app.WithContext(ctx).Save(source); err != nil {
		t.Fatal(err)
	}
	if live(child.Id, group.Id) != 0 || live(draftID, group.Id) != 0 {
		t.Fatal("expected the copies removed with their source")
	}
}

// changes returns the changed attributes of the document's event.
func (f *fixture) changes(t *testing.T, name, documentID string) map[string]any {
	t.Helper()
	ev, err := f.app.FindFirstRecordByFilter("events", "name = {:n} && documentId = {:d}", dbx.Params{"n": name, "d": documentID})
	if err != nil {
		t.Fatal(err)
	}
	var changes struct {
		Attributes map[string]any `json:"attributes"`
	}
	if err := ev.UnmarshalJSONField("changes", &changes); err != nil {
		t.Fatal(err)
	}
	return changes.Attributes
}

func TestUpdatePublish(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	parent := f.doc(t, f.open, f.member, "Parent", nil)
	draft := member.Post("/api/documents.create", map[string]any{"title": "Draft"}).Expect(t, http.StatusOK).Data()
	id := draft["id"].(string)

	member.Post("/api/documents.update", map[string]any{"id": id, "publish": true}).Expect(t, http.StatusBadRequest)
	member.Post("/api/documents.update", map[string]any{"id": id, "publish": true, "collectionId": f.closed.Id}).Expect(t, http.StatusForbidden)
	data := member.Post("/api/documents.update", map[string]any{"id": id, "publish": true, "collectionId": f.open.Id}).Expect(t, http.StatusOK).Data()
	if data["publishedAt"] == nil || data["collectionId"] != f.open.Id {
		t.Fatalf("expected a published document, got %v", data)
	}
	if got := ids(f.tree(t, f.open)); !slices.Equal(got, []string{id, parent.Id}) || f.events(t, "documents.publish", id) != 1 {
		t.Fatalf("expected the document first in the structure with an event: %v", got)
	}
}

// Outline waits on the document's row lock for a concurrent save, such as
// the collaboration server writing the first state; documents.update
// applies its text again over that save rather than refusing it.
func TestUpdateAppliesTextAgainAfterConcurrentSave(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	d := f.doc(t, f.open, f.member, "Doc", map[string]any{"text": "Original", "content": nil})
	live, _ := f.stub.MarkdownToProsemirror(t.Context(), "Edited live")
	state, _ := f.stub.ProsemirrorToState(t.Context(), live)

	var bases []content.Update
	f.onApplyUpdate(t, func(u content.Update) {
		bases = append(bases, u)
		if len(bases) == 1 {
			if _, err := f.app.DB().Update("documents", dbx.Params{"state": state}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
				t.Error(err)
			}
		}
	})
	data := member.Post("/api/documents.update", map[string]any{"id": d.Id, "text": "More", "editMode": "append"}).Expect(t, http.StatusOK).Data()
	if data["text"] != "Edited live\n\nMore" {
		t.Fatalf("text = %q", data["text"])
	}
	if len(bases) != 2 || bases[0].State != "" || bases[1].State != state {
		t.Fatalf("applied over %+v", bases)
	}

	// A document that keeps changing is refused after the last attempt.
	bases = nil
	f.onApplyUpdate(t, func(content.Update) {
		if _, err := f.app.DB().Update("documents", dbx.Params{"revisionCount": dbx.NewExp("revisionCount + 1")}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
			t.Error(err)
		}
	})
	member.Post("/api/documents.update", map[string]any{"id": d.Id, "text": "Never"}).
		ExpectError(t, http.StatusConflict, "Document was modified during the update")
	if len(bases) != 3 {
		t.Fatalf("applied %d times, want 3", len(bases))
	}
}
