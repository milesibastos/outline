package documents_test

// Go versions of the icon cases of documents.test.ts (#documents.update),
// and of zodIconType on the other document and template routes.

import (
	"net/http"
	"testing"
)

func TestNodeDocumentIcons(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	t.Run("should fail to update an invalid icon value", func(t *testing.T) {
		d := f.doc(t, f.open, f.member, "Doc", nil)
		res := member.Post("/api/documents.update", map[string]any{"id": d.Id, "icon": ":)"}).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "icon: Invalid input" {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("should successfully update the icon", func(t *testing.T) {
		d := f.doc(t, f.open, f.member, "Doc", nil)
		data := member.Post("/api/documents.update", map[string]any{"id": d.Id, "icon": "beaker", "color": "#FFDDEE"}).Expect(t, http.StatusOK).Data()
		if data["icon"] != "beaker" || data["color"] != "#FFDDEE" {
			t.Fatalf("unexpected document %v", data)
		}
	})

	t.Run("should successfully remove the icon", func(t *testing.T) {
		d := f.doc(t, f.open, f.member, "Doc", map[string]any{"icon": "beaker", "color": "#FFDDEE"})
		data := member.Post("/api/documents.update", map[string]any{"id": d.Id, "icon": nil, "color": nil}).Expect(t, http.StatusOK).Data()
		if data["icon"] != nil || data["color"] != nil {
			t.Fatalf("unexpected document %v", data)
		}
	})

	t.Run("documents.create checks the icon", func(t *testing.T) {
		member.Post("/api/documents.create", map[string]any{"title": "Doc", "collectionId": f.open.Id, "icon": "nonsRence"}).Expect(t, http.StatusBadRequest)
		member.Post("/api/documents.create", map[string]any{"title": "Doc", "collectionId": f.open.Id, "icon": "🚀"}).Expect(t, http.StatusOK)
	})

	t.Run("templates.create and templates.update check the icon", func(t *testing.T) {
		admin := f.as(t, f.admin)
		admin.Post("/api/templates.create", map[string]any{"title": "Template", "data": paragraphs("hello"), "icon": ""}).Expect(t, http.StatusBadRequest)
		data := admin.Post("/api/templates.create", map[string]any{"title": "Template", "data": paragraphs("hello"), "icon": "beaker"}).Expect(t, http.StatusOK).Data()
		admin.Post("/api/templates.update", map[string]any{"id": data["id"], "icon": "nonsRence"}).Expect(t, http.StatusBadRequest)
	})
}
