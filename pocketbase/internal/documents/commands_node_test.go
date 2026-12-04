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
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

// onApplyUpdate runs fn first in each of the stub sidecar's ApplyUpdate
// calls until the test ends, after any hook set before it.
func (f *fixture) onApplyUpdate(t *testing.T, fn func(content.Update)) {
	prev := f.stub.OnApplyUpdate
	f.stub.OnApplyUpdate = func(u content.Update) {
		if prev != nil {
			prev(u)
		}
		fn(u)
	}
	t.Cleanup(func() { f.stub.OnApplyUpdate = prev })
}

// slowUpdates delays each save of an existing document by 2 ms until the
// test ends, so a save that is not silent stamps an updatedAt after the
// createdAt of the same request.
func (f *fixture) slowUpdates(t *testing.T) {
	id := f.app.OnRecordUpdate("documents").BindFunc(func(e *core.RecordEvent) error {
		time.Sleep(2 * time.Millisecond)
		return e.Next()
	})
	t.Cleanup(func() { f.app.OnRecordUpdate("documents").Unbind(id) })
}

// sidecarActors records the actor of each text update sent to the
// sidecar, who it attributes new mentions to.
func (f *fixture) sidecarActors(t *testing.T) *[]string {
	actors := &[]string{}
	f.onApplyUpdate(t, func(u content.Update) { *actors = append(*actors, u.ActorID) })
	return actors
}

func TestNodeDocumentCreator(t *testing.T) {
	f := setup(t)
	create := func(t *testing.T, body map[string]any) map[string]any {
		t.Helper()
		return f.as(t, f.member).Post("/api/documents.create", body).Expect(t, http.StatusOK).Data()
	}

	t.Run("should attribute Markdown mentions to the authenticated writer", func(t *testing.T) {
		actors := f.sidecarActors(t)
		create(t, map[string]any{"title": "Mentions", "text": "@[Other](mention://user/" + f.other.Id + ")"})
		if !slices.Equal(*actors, []string{f.member.Id}) {
			t.Fatalf("sidecar actors = %v, want the writer", *actors)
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
			data := create(t, map[string]any{"title": "Draft Document", "text": "Draft content", "collectionId": f.open.Id, "publish": false})
			if data["publishedAt"] != nil {
				t.Fatalf("publishedAt = %v", data["publishedAt"])
			}
		})

		t.Run("should publish document when publish is true", func(t *testing.T) {
			data := create(t, map[string]any{"title": "Published Document", "text": "Published content", "collectionId": f.open.Id, "publish": true})
			if data["publishedAt"] == nil {
				t.Fatal("expected publishedAt")
			}
		})

		// documentCreator publishes with silent: true, and saves the owners
		// silently too, so a new document reads as created, not updated.
		t.Run("should publish and assign owners silently", func(t *testing.T) {
			f.slowUpdates(t)
			data := f.as(t, f.admin).Post("/api/documents.create", map[string]any{
				"title": "Silent", "collectionId": f.open.Id, "publish": true, "ownerIds": []string{f.other.Id},
			}).Expect(t, http.StatusOK).Data()
			d := f.find(t, "documents", data["id"].(string))
			if data["publishedAt"] == nil || data["updatedAt"] != data["createdAt"] ||
				!d.GetDateTime("updatedAt").Equal(d.GetDateTime("createdAt")) || d.GetString("lastModifiedById") != f.admin.Id {
				t.Fatalf("document = %v", d.PublicExport())
			}
			if f.events(t, "documents.publish", d.Id) != 1 {
				t.Fatal("expected a publish event")
			}
		})

		// After the silent publish, PocketBase keeps the restored updatedAt
		// on the next save of the same record, so only a draft shows
		// whether the owners save itself is silent.
		t.Run("should assign owners to a draft silently", func(t *testing.T) {
			f.slowUpdates(t)
			data := f.as(t, f.admin).Post("/api/documents.create", map[string]any{
				"title": "Silent draft", "collectionId": f.open.Id, "ownerIds": []string{f.other.Id},
			}).Expect(t, http.StatusOK).Data()
			d := f.find(t, "documents", data["id"].(string))
			if data["publishedAt"] != nil || data["updatedAt"] != data["createdAt"] ||
				!d.GetDateTime("updatedAt").Equal(d.GetDateTime("createdAt")) || !slices.Equal(d.GetStringSlice("ownerIds"), []string{f.other.Id}) {
				t.Fatalf("document = %v", d.PublicExport())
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

	// The sidecar attributes the mentions; Go sends it the writer in every
	// mode, and saves the collaborative state it returns with the content.
	for _, mode := range []string{"replace", "append", "prepend", "patch"} {
		t.Run("should attribute new mentions and preserve existing actors in "+mode+" mode", func(t *testing.T) {
			d := f.doc(t, f.open, f.admin, "Mentions", map[string]any{"text": "replace me", "content": nil, "state": stubState(t, "replace me")})
			actors := f.sidecarActors(t)
			body := map[string]any{"id": d.Id, "text": "@[Writer](mention://user/" + f.member.Id + ")", "editMode": mode}
			if mode == "patch" {
				body["findText"] = "replace me"
			}
			update(t, f.member, body)
			if !slices.Equal(*actors, []string{f.member.Id}) {
				t.Fatalf("sidecar actors = %v, want the writer", *actors)
			}
			got := f.find(t, "documents", d.Id)
			if got.GetString("state") == "" {
				t.Fatal("expected collaborative state to be persisted")
			}
			state, err := f.stub.StateToProsemirror(t.Context(), got.GetString("state"))
			if err != nil {
				t.Fatal(err)
			}
			var fromState, saved any
			if err := json.Unmarshal(state, &fromState); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(got.GetString("content")), &saved); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(fromState, saved) {
				t.Fatalf("state = %s, content = %s", state, got.GetString("content"))
			}
		})
	}

	t.Run("should change lastModifiedById", func(t *testing.T) {
		d := f.doc(t, f.open, f.admin, "Doc", nil)
		update(t, f.member, map[string]any{"id": d.Id, "text": "Changed"})
		if got := f.find(t, "documents", d.Id).GetString("lastModifiedById"); got != f.member.Id {
			t.Fatalf("lastModifiedById = %s", got)
		}
		if n := f.events(t, "documents.update", d.Id); n != 1 {
			t.Fatalf("documents.update events = %d, want 1", n)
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

	t.Run("should notify collaboration server when text changes", func(t *testing.T) {
		d := f.doc(t, f.open, f.admin, "Doc", map[string]any{"text": "Initial text", "state": stubState(t, "Initial text")})
		f.stub.Reloaded = nil
		update(t, f.member, map[string]any{"id": d.Id, "text": "Changed content"})
		if !slices.Equal(f.stub.Reloaded, []string{d.Id}) {
			t.Fatalf("reloaded = %v", f.stub.Reloaded)
		}
	})

	t.Run("should not notify collaboration server when only title changes", func(t *testing.T) {
		d := f.doc(t, f.open, f.admin, "Doc", map[string]any{"state": stubState(t, "")})
		f.stub.Reloaded = nil
		update(t, f.member, map[string]any{"id": d.Id, "title": "New Title"})
		if len(f.stub.Reloaded) != 0 {
			t.Fatalf("reloaded = %v", f.stub.Reloaded)
		}
	})

	t.Run("should keep the loaded collection when the title changes", func(t *testing.T) {
		collection := f.buildCollection(t, f.member, "read_write", "")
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
			}).ExpectError(t, http.StatusBadRequest, "The specified text was not found in the document")
			if got := f.find(t, "documents", d.Id).GetString("text"); got != "Hello world" {
				t.Fatalf("text = %q", got)
			}
		})
	})

	t.Run("does not save text over state of a later generation", func(t *testing.T) {
		d := f.doc(t, f.open, f.member, "Doc", map[string]any{"text": "Original", "content": nil})

		// The collaboration server writes a new generation while the
		// sidecar applies the edit.
		f.onApplyUpdate(t, func(content.Update) {
			if _, err := f.app.DB().Update("documents", dbx.Params{"stateGeneration": 1}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
				t.Error(err)
			}
		})
		f.as(t, f.member).Post("/api/documents.update", map[string]any{"id": d.Id, "text": "Stale edit"}).
			ExpectError(t, http.StatusConflict, "Document was modified during the update")
		if got := f.find(t, "documents", d.Id).GetString("text"); got != "Original" {
			t.Fatalf("text = %q", got)
		}
	})
}
