package documents_test

// These tests port the documents.unpublish and documents.templatize tests
// of server/routes/api/documents/documents.test.ts. Each subtest is named
// after the Node test it ports.

import (
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
)

func TestNodeDocumentsUnpublish(t *testing.T) {
	f := setup(t)

	unpublished := func(t *testing.T, res map[string]any, id, updatedBy string) {
		t.Helper()
		if res["id"] != id || res["publishedAt"] != nil || res["updatedBy"].(map[string]any)["id"] != updatedBy {
			t.Fatalf("unexpected document %v", res)
		}
	}

	t.Run("should require id", func(t *testing.T) {
		expectInvalidID(t, f.as(t, f.buildUser(t, nil, "")).Post("/api/documents.unpublish", nil))
	})

	t.Run("should unpublish a document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, nil)
		res := f.as(t, user).Post("/api/documents.unpublish", map[string]any{"id": d.Id}).Expect(t, http.StatusOK)
		data := res.Data()
		unpublished(t, data, d.Id, user.Id)
		if data["createdBy"].(map[string]any)["id"] != user.Id {
			t.Fatalf("unexpected createdBy %v", data["createdBy"])
		}
		if a := abilities(res); a["createChildDocument"] != false || a["update"] != true {
			t.Fatalf("unexpected abilities %v", a)
		}
		if f.find(t, "documents", d.Id).GetString("createdById") != user.Id {
			t.Fatal("expected the creator kept")
		}
	})

	t.Run("should remove the collection and parent when detaching", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		parent := f.buildDocument(t, user, nil)
		d := f.buildDocument(t, user, map[string]any{"collectionId": parent.GetString("outlineCollectionId"), "parentDocumentId": parent.Id})
		f.as(t, user).Post("/api/documents.unpublish", map[string]any{"id": d.Id, "detach": true}).Expect(t, http.StatusOK)
		reloaded := f.find(t, "documents", d.Id)
		if reloaded.GetString("publishedAt") != "" || reloaded.GetString("outlineCollectionId") != "" || reloaded.GetString("parentDocumentId") != "" {
			t.Fatalf("unexpected document %v", reloaded.PublicExport())
		}
	})

	// The Node test then calls shares.info, which answers 404 for a share
	// that is not published; the shares package tests that endpoint.
	t.Run("should disable public shares when unpublishing a document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, nil)
		share := f.share(t, d, map[string]any{"teamId": user.GetString("teamId"), "userId": user.Id})
		f.as(t, user).Post("/api/documents.unpublish", map[string]any{"id": d.Id}).Expect(t, http.StatusOK)
		if f.find(t, "shares", share.Id).GetBool("published") {
			t.Fatal("expected the share unpublished")
		}
	})

	t.Run("should unpublish a document with archived children", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, nil)
		child := f.buildDocument(t, user, map[string]any{"collectionId": d.GetString("outlineCollectionId"), "parentDocumentId": d.Id})
		f.archive(t, child, user)
		data := f.as(t, user).Post("/api/documents.unpublish", map[string]any{"id": d.Id}).Expect(t, http.StatusOK).Data()
		unpublished(t, data, d.Id, user.Id)
	})

	t.Run("should unpublish another users document", func(t *testing.T) {
		team := f.buildTeam(t)
		user := f.buildUser(t, team, "")
		c := f.buildCollection(t, user, "read_write", "")
		d := f.buildDocument(t, f.buildUser(t, team, ""), map[string]any{"collectionId": c.Id})
		data := f.as(t, user).Post("/api/documents.unpublish", map[string]any{"id": d.Id}).Expect(t, http.StatusOK).Data()
		unpublished(t, data, d.Id, user.Id)
		if f.find(t, "documents", d.Id).GetString("createdById") != user.Id {
			t.Fatal("expected the actor to become the creator of the draft")
		}
	})

	t.Run("should fail to unpublish a draft document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDraftDocument(t, user, nil)
		f.as(t, user).Post("/api/documents.unpublish", map[string]any{"id": d.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should fail to unpublish a deleted document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, nil)
		f.destroy(t, d, user)
		f.as(t, user).Post("/api/documents.unpublish", map[string]any{"id": d.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should fail to unpublish an archived document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, nil)
		f.archive(t, d, user)
		f.as(t, user).Post("/api/documents.unpublish", map[string]any{"id": d.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should require authentication", func(t *testing.T) {
		d := f.buildDocument(t, f.buildUser(t, nil, ""), nil)
		f.as(t, nil).Post("/api/documents.unpublish", map[string]any{"id": d.Id}).Expect(t, http.StatusUnauthorized)
	})
}

func TestNodeDocumentsTemplatize(t *testing.T) {
	f := setup(t)

	// templatize templatizes a document of a collection of the actor's,
	// published or not, into that collection or, as a workspace admin,
	// into the workspace.
	templatize := func(t *testing.T, publish, inCollection bool) {
		t.Helper()
		role := "admin"
		if inCollection {
			role = ""
		}
		user := f.buildUser(t, nil, role)
		c := f.buildCollection(t, user, "read_write", "")
		d := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		body := map[string]any{"id": d.Id, "publish": publish}
		if inCollection {
			body["collectionId"] = c.Id
		}
		data := f.as(t, user).Post("/api/documents.templatize", body).Expect(t, http.StatusOK).Data()
		if (data["publishedAt"] != nil) != publish {
			t.Fatalf("unexpected publishedAt %v", data["publishedAt"])
		}
		if inCollection && data["collectionId"] != c.Id || !inCollection && data["collectionId"] != nil {
			t.Fatalf("unexpected collectionId %v", data["collectionId"])
		}
	}

	t.Run("should require id", func(t *testing.T) {
		expectInvalidID(t, f.as(t, f.buildUser(t, nil, "")).Post("/api/documents.templatize", nil))
	})

	t.Run("should require publish", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, nil)
		f.as(t, user).Post("/api/documents.templatize", map[string]any{"id": d.Id}).
			ExpectError(t, http.StatusBadRequest, "publish: Invalid input: expected boolean, received undefined")
	})

	t.Run("should create a published non-workspace template", func(t *testing.T) {
		templatize(t, true, true)
	})

	t.Run("should create a published workspace template", func(t *testing.T) {
		templatize(t, true, false)
	})

	t.Run("should create a draft non-workspace template", func(t *testing.T) {
		templatize(t, false, true)
	})

	t.Run("should create a draft workspace template", func(t *testing.T) {
		templatize(t, false, false)
	})

	t.Run("should create a template in a different collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "read_write", "")
		another := f.buildCollection(t, user, "read_write", "")
		d := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		data := f.as(t, user).Post("/api/documents.templatize", map[string]any{"id": d.Id, "collectionId": another.Id, "publish": true}).Expect(t, http.StatusOK).Data()
		if data["publishedAt"] == nil || data["collectionId"] != another.Id {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("should not allow non-admin to create workspace template", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "read_write", "")
		d := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		f.as(t, user).Post("/api/documents.templatize", map[string]any{"id": d.Id, "publish": true}).Expect(t, http.StatusForbidden)
	})

	t.Run("should not allow editor without collection admin to templatize", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "", "")

		// Downgrade user from Admin (default for creator) to ReadWrite
		if _, err := f.app.DB().Update("user_permissions", dbx.Params{"permission": "read_write"}, dbx.HashExp{"userId": user.Id, "outlineCollectionId": c.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		d := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		f.as(t, user).Post("/api/documents.templatize", map[string]any{"id": d.Id, "collectionId": c.Id, "publish": true}).Expect(t, http.StatusForbidden)
	})
}
