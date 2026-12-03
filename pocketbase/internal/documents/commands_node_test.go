package documents_test

// These tests port server/commands/documentCreator.test.ts and
// documentUpdater.test.ts through documents.create and documents.update,
// which run those commands in Go.
//
// How Markdown becomes content is the sidecar's work: parsing, mentions and
// their actors, custom emoji, and the append, prepend and patch edits of
// MarkdownEditHelper. Those cases are ported in
// server/sidecar/commands.test.ts. Here the stub sidecar stands in, and the
// cases check what Go does around it. Cases for callers the Go API doesn't
// have (content or state sent to documentCreator, apiImportId) are left
// out; imports set their metadata in internal/imports.

import (
	"net/http"
	"slices"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

func TestNodeDocumentCreator(t *testing.T) {
	f := setup(t)
	create := func(t *testing.T, body map[string]any) map[string]any {
		t.Helper()
		return f.as(t, f.member).Post("/api/documents.create", body).Expect(t, http.StatusOK).Data()
	}

	t.Run("should attribute Markdown mentions to the authenticated writer", func(t *testing.T) {
		var actors []string
		f.stub.OnApplyUpdate = func(u content.Update) { actors = append(actors, u.ActorID) }
		t.Cleanup(func() { f.stub.OnApplyUpdate = nil })
		create(t, map[string]any{"title": "Mentions", "text": "@[Other](mention://user/" + f.other.Id + ")"})
		if !slices.Equal(actors, []string{f.member.Id}) {
			t.Fatalf("sidecar actors = %v, want the writer", actors)
		}
	})

	t.Run("content vs text priority", func(t *testing.T) {
		t.Run("should use text when content is not provided", func(t *testing.T) {
			data := create(t, map[string]any{"title": "Test Document", "text": "This is plain text", "collectionId": f.open.Id})
			if data["text"] != "This is plain text" {
				t.Fatalf("text = %v", data["text"])
			}
		})

		t.Run("should create empty document when neither content nor text is provided", func(t *testing.T) {
			data := create(t, map[string]any{"title": "Empty Document", "collectionId": f.open.Id})
			if data["text"] != "" || data["title"] != "Empty Document" {
				t.Fatalf("document = %v", data)
			}
		})
	})

	t.Run("basic document creation", func(t *testing.T) {
		t.Run("should create a basic document", func(t *testing.T) {
			data := create(t, map[string]any{"title": "Test Document", "text": "This is a test document", "collectionId": f.open.Id})
			d := f.find(t, "documents", data["id"].(string))
			if d.GetString("title") != "Test Document" || d.GetString("text") != "This is a test document" ||
				d.GetString("outlineCollectionId") != f.open.Id || d.GetString("createdById") != f.member.Id ||
				d.GetString("lastModifiedById") != f.member.Id || d.GetString("teamId") != f.team.Id {
				t.Fatalf("document = %v", d.PublicExport())
			}
		})

		t.Run("should create document with custom properties", func(t *testing.T) {
			data := create(t, map[string]any{
				"title": "Custom Document", "text": "Custom content", "collectionId": f.open.Id,
				"icon": "📄", "color": "#FF0000", "fullWidth": true,
			})
			if data["icon"] != "📄" || data["color"] != "#FF0000" || data["fullWidth"] != true {
				t.Fatalf("document = %v", data)
			}
		})

		t.Run("should create document as draft when publish is false", func(t *testing.T) {
			data := create(t, map[string]any{"title": "Draft Document", "collectionId": f.open.Id, "publish": false})
			if data["publishedAt"] != nil {
				t.Fatalf("publishedAt = %v", data["publishedAt"])
			}
		})

		t.Run("should publish document when publish is true", func(t *testing.T) {
			data := create(t, map[string]any{"title": "Published Document", "collectionId": f.open.Id, "publish": true})
			if data["publishedAt"] == nil {
				t.Fatal("expected publishedAt")
			}
		})

		// documents.create checks this before documentCreator does, with
		// the message of its schema.
		t.Run("should throw error when trying to publish without collection", func(t *testing.T) {
			f.as(t, f.member).Post("/api/documents.create", map[string]any{"title": "Invalid Document", "text": "Content", "publish": true}).
				ExpectError(t, http.StatusBadRequest, "collectionId or parentDocumentId is required to publish")
		})
	})

	t.Run("template document handling", func(t *testing.T) {
		t.Run("should create document from template", func(t *testing.T) {
			template := f.template(t, "Template Document", "Template content", map[string]any{
				"outlineCollectionId": f.open.Id, "icon": "📋", "color": "#00FF00", "fullWidth": true,
			})
			data := create(t, map[string]any{"title": "From Template", "templateId": template.Id, "collectionId": f.open.Id})
			if data["title"] != "From Template" || data["icon"] != "📋" || data["color"] != "#00FF00" || data["fullWidth"] != true {
				t.Fatalf("document = %v", data)
			}
		})

		t.Run("should use template title when no title provided", func(t *testing.T) {
			template := f.template(t, "Template Title", "Template content", map[string]any{"outlineCollectionId": f.open.Id})
			data := create(t, map[string]any{"templateId": template.Id, "collectionId": f.open.Id})
			if data["title"] != "Template Title" {
				t.Fatalf("title = %v", data["title"])
			}
		})
	})

	t.Run("parent document handling", func(t *testing.T) {
		t.Run("should create child document", func(t *testing.T) {
			parent := f.doc(t, f.open, f.member, "Parent Document", nil)
			data := create(t, map[string]any{
				"title": "Child Document", "text": "Child content", "parentDocumentId": parent.Id, "collectionId": f.open.Id,
			})
			if data["parentDocumentId"] != parent.Id {
				t.Fatalf("parentDocumentId = %v", data["parentDocumentId"])
			}
		})
	})
}

func TestNodeDocumentUpdater(t *testing.T) {
	f := setup(t)
	update := func(t *testing.T, user *core.Record, body map[string]any) map[string]any {
		t.Helper()
		return f.as(t, user).Post("/api/documents.update", body).Expect(t, http.StatusOK).Data()
	}

	for _, mode := range []string{"replace", "append", "prepend", "patch"} {
		t.Run("should attribute new mentions and preserve existing actors in "+mode+" mode", func(t *testing.T) {
			d := f.doc(t, f.open, f.admin, "Mentions", map[string]any{"text": "replace me", "content": nil})
			var actors []string
			f.stub.OnApplyUpdate = func(u content.Update) { actors = append(actors, u.ActorID) }
			t.Cleanup(func() { f.stub.OnApplyUpdate = nil })
			body := map[string]any{"id": d.Id, "text": "@[Writer](mention://user/" + f.member.Id + ")", "editMode": mode}
			if mode == "patch" {
				body["findText"] = "replace me"
			}
			update(t, f.member, body)
			if !slices.Equal(actors, []string{f.member.Id}) {
				t.Fatalf("sidecar actors = %v, want the writer", actors)
			}
		})
	}

	t.Run("should change lastModifiedById", func(t *testing.T) {
		d := f.doc(t, f.open, f.admin, "Doc", nil)
		update(t, f.member, map[string]any{"id": d.Id, "text": "Changed"})
		if got := f.find(t, "documents", d.Id).GetString("lastModifiedById"); got != f.member.Id {
			t.Fatalf("lastModifiedById = %s", got)
		}
		var latest []struct {
			Name       string `db:"name"`
			DocumentID string `db:"documentId"`
		}
		err := f.app.DB().Select("name", "documentId").From("events").
			Where(dbx.HashExp{"teamId": f.team.Id}).OrderBy("createdAt DESC", "rowid DESC").Limit(1).All(&latest)
		if err != nil || len(latest) != 1 || latest[0].Name != "documents.update" || latest[0].DocumentID != d.Id {
			t.Fatalf("latest event = %v (%v)", latest, err)
		}
	})

	t.Run("should change lastModifiedById when republishing an already published document", func(t *testing.T) {
		d := f.doc(t, f.open, f.admin, "Doc", nil)
		update(t, f.member, map[string]any{"id": d.Id, "text": "Changed", "publish": true})
		got := f.find(t, "documents", d.Id)
		if got.GetString("createdById") != f.admin.Id || got.GetString("lastModifiedById") != f.member.Id {
			t.Fatalf("document = %v", got.PublicExport())
		}
	})

	t.Run("should not change lastModifiedById or generate event if nothing changed", func(t *testing.T) {
		d := f.doc(t, f.open, f.admin, "Doc", nil)
		update(t, f.member, map[string]any{"id": d.Id, "title": "Doc"})
		if got := f.find(t, "documents", d.Id).GetString("lastModifiedById"); got == f.member.Id {
			t.Fatal("expected lastModifiedById unchanged")
		}
		if n := f.events(t, "documents.update", d.Id); n != 0 {
			t.Fatalf("documents.update events = %d", n)
		}
	})

	// withState gives the document collaborative state, as an editing
	// session does.
	withState := func(t *testing.T, d *core.Record) {
		t.Helper()
		state, err := f.stub.ProsemirrorToState(t.Context(), []byte(d.GetString("content")))
		if err != nil {
			t.Fatal(err)
		}
		d = f.find(t, "documents", d.Id)
		d.Set("state", state)
		if err := f.app.Save(d); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("should notify collaboration server when text changes", func(t *testing.T) {
		d := f.doc(t, f.open, f.admin, "Doc", map[string]any{"text": "Initial text", "content": nil})
		withState(t, d)
		f.stub.Reloaded = nil
		update(t, f.member, map[string]any{"id": d.Id, "text": "Changed content"})
		if !slices.Equal(f.stub.Reloaded, []string{d.Id}) {
			t.Fatalf("reloaded = %v", f.stub.Reloaded)
		}
	})

	t.Run("should not notify collaboration server when only title changes", func(t *testing.T) {
		d := f.doc(t, f.open, f.admin, "Doc", nil)
		withState(t, d)
		f.stub.Reloaded = nil
		update(t, f.member, map[string]any{"id": d.Id, "title": "New Title"})
		if len(f.stub.Reloaded) != 0 {
			t.Fatalf("reloaded = %v", f.stub.Reloaded)
		}
	})

	t.Run("should keep the loaded collection when the title changes", func(t *testing.T) {
		c := f.as(t, f.member).Post("/api/collections.create", map[string]any{"name": "Titles", "permission": "read_write"}).Expect(t, http.StatusOK).Data()
		collection := f.find(t, "collections", c["id"].(string))
		d := f.doc(t, collection, f.member, "Doc", nil)
		update(t, f.member, map[string]any{"id": d.Id, "title": "New Title"})
		if nodes := f.tree(t, collection); len(nodes) != 1 || nodes[0].Title != "New Title" {
			t.Fatalf("structure = %+v", nodes)
		}
	})

	t.Run("patch", func(t *testing.T) {
		// The sidecar refuses the patch; Go answers with its message.
		t.Run("should throw when findText is not found in document", func(t *testing.T) {
			d := f.doc(t, f.open, f.admin, "Doc", map[string]any{"text": "Hello world", "content": nil})
			f.as(t, f.member).Post("/api/documents.update", map[string]any{
				"id": d.Id, "text": "x", "editMode": "patch", "findText": "absent",
			}).ExpectError(t, http.StatusBadRequest, "findText not found")
			if got := f.find(t, "documents", d.Id).GetString("text"); got != "Hello world" {
				t.Fatalf("text = %q", got)
			}
		})
	})

	t.Run("does not save text over state of a later generation", func(t *testing.T) {
		d := f.doc(t, f.open, f.member, "Doc", map[string]any{"text": "Original", "content": nil})

		// The collaboration server writes a new generation while the
		// sidecar applies the edit.
		f.stub.OnApplyUpdate = func(content.Update) {
			if _, err := f.app.DB().Update("documents", dbx.Params{"stateGeneration": 1}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
				t.Error(err)
			}
		}
		t.Cleanup(func() { f.stub.OnApplyUpdate = nil })
		f.as(t, f.member).Post("/api/documents.update", map[string]any{"id": d.Id, "text": "Stale edit"}).
			ExpectError(t, http.StatusConflict, "Document was modified during the update")
		if got := f.find(t, "documents", d.Id).GetString("text"); got != "Original" {
			t.Fatalf("text = %q", got)
		}
	})
}
