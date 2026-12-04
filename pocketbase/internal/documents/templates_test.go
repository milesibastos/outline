package documents_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
)

// templateData is a template's ProseMirror content.
var templateData = paragraphs("Agenda")

func (f *fixture) templateEvents(t *testing.T, name, id string) int {
	t.Helper()
	return f.count(t, "events", dbx.HashExp{"name": name, "modelId": id, "documentId": ""})
}

// allowMemberTemplates lets members manage the open collection's templates.
func (f *fixture) allowMemberTemplates(t *testing.T) {
	t.Helper()
	if err := f.app.Save(withField(f.find(t, "collections", f.open.Id), "templateManagement", "read_write")); err != nil {
		t.Fatal(err)
	}
}

func TestTemplatesCreateAndRead(t *testing.T) {
	f := setup(t)
	admin, member, viewer := f.as(t, f.admin), f.as(t, f.member), f.as(t, f.viewer)

	// Workspace templates are for admins, collection ones for whoever can
	// manage the collection's templates.
	member.Post("/api/templates.create", map[string]any{"title": "Meeting", "data": templateData}).Expect(t, http.StatusForbidden)
	member.Post("/api/templates.create", map[string]any{"title": "Meeting", "data": templateData, "collectionId": f.closed.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/templates.create", map[string]any{"title": "Empty"}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/templates.create", map[string]any{"title": "No nodes", "data": map[string]any{"type": "doc", "content": []any{}}}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/templates.create", map[string]any{"title": "Long icon", "data": templateData, "icon": strings.Repeat("x", 51)}).Expect(t, http.StatusBadRequest)
	res := admin.Post("/api/templates.create", map[string]any{"title": "Meeting", "data": templateData, "icon": "📅"}).Expect(t, http.StatusOK)
	workspace := res.Data()
	if workspace["url"] != "/settings/templates/meeting-"+workspace["urlId"].(string) || workspace["collectionId"] != nil ||
		workspace["publishedAt"] == nil || workspace["icon"] != "📅" || workspace["createdBy"].(map[string]any)["id"] != f.admin.Id {
		t.Fatalf("unexpected template %v", workspace)
	}
	if p := res.JSON["policies"].([]any)[0].(map[string]any)["abilities"].(map[string]any); p["update"] != true || p["restore"] != false {
		t.Fatalf("unexpected policy %v", p)
	}
	id := workspace["id"].(string)
	if f.templateEvents(t, "templates.create", id) != 1 {
		t.Fatal("expected a templates.create event without a document")
	}

	// A draft in a collection, which its creator alone reads.
	draft := admin.Post("/api/templates.create", map[string]any{"title": "Draft", "collectionId": f.open.Id, "publish": false}).Expect(t, http.StatusOK).Data()
	if draft["publishedAt"] != nil || draft["data"].(map[string]any)["type"] != "doc" {
		t.Fatalf("unexpected draft %v", draft)
	}
	member.Post("/api/templates.info", map[string]any{"id": draft["id"]}).Expect(t, http.StatusForbidden)
	member.Post("/api/templates.info", map[string]any{"id": id}).Expect(t, http.StatusOK)
	member.Post("/api/templates.info", map[string]any{"id": "0b4f1c1e-0000-4000-8000-000000000001"}).Expect(t, http.StatusNotFound)

	// Templates are not documents, nor documents templates.
	member.Post("/api/documents.info", map[string]any{"id": id}).Expect(t, http.StatusForbidden)
	doc := f.doc(t, f.open, f.member, "Doc", nil)
	member.Post("/api/templates.info", map[string]any{"id": doc.Id}).Expect(t, http.StatusNotFound)

	// The list leaves out other users' drafts and templates of collections
	// the actor cannot read.
	admin.Post("/api/templates.create", map[string]any{"title": "Secret", "data": templateData, "collectionId": f.closed.Id}).Expect(t, http.StatusOK)
	list := member.Post("/api/templates.list", map[string]any{"sort": "title", "direction": "ASC"}).Expect(t, http.StatusOK)
	if got := titles(list.List()); !slices.Equal(got, []string{"Meeting"}) || list.JSON["pagination"].(map[string]any)["total"] != float64(1) {
		t.Fatalf("unexpected member templates %v", list.JSON)
	}
	if got := titles(admin.Post("/api/templates.list", map[string]any{"sort": "title", "direction": "ASC"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Draft", "Meeting", "Secret"}) {
		t.Fatalf("unexpected admin templates %v", got)
	}
	if got := titles(admin.Post("/api/templates.list", map[string]any{"query": "eet"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Meeting"}) {
		t.Fatalf("unexpected search %v", got)
	}

	// The query ignores case and accents, as unaccent(LOWER()) does.
	if got := titles(admin.Post("/api/templates.list", map[string]any{"query": "MÉE"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Meeting"}) {
		t.Fatalf("unexpected accented search %v", got)
	}
	if got := titles(admin.Post("/api/templates.list", map[string]any{"collectionId": f.closed.Id}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Secret"}) {
		t.Fatalf("unexpected collection templates %v", got)
	}
	member.Post("/api/templates.list", map[string]any{"collectionId": f.closed.Id}).Expect(t, http.StatusForbidden)
	viewer.Post("/api/templates.list", map[string]any{"sort": "popularity"}).Expect(t, http.StatusBadRequest)

	// The documents list does not show templates.
	for _, d := range member.Post("/api/documents.list", nil).Expect(t, http.StatusOK).List() {
		if d["title"] == "Meeting" {
			t.Fatal("expected no template among documents")
		}
	}
}

func TestTemplatesUpdateDeleteRestore(t *testing.T) {
	f := setup(t)
	admin, member := f.as(t, f.admin), f.as(t, f.member)
	draft := admin.Post("/api/templates.create", map[string]any{"title": "Draft", "publish": false}).Expect(t, http.StatusOK).Data()
	id := draft["id"].(string)

	member.Post("/api/templates.update", map[string]any{"id": id, "title": "Mine"}).Expect(t, http.StatusForbidden)
	admin.Post("/api/templates.update", map[string]any{"id": id, "publish": true}).Expect(t, http.StatusBadRequest)
	updated := admin.Post("/api/templates.update", map[string]any{"id": id, "title": "Weekly", "data": templateData, "publish": true, "fullWidth": true, "collectionId": f.open.Id}).Expect(t, http.StatusOK).Data()
	if updated["title"] != "Weekly" || updated["publishedAt"] == nil || updated["fullWidth"] != true || updated["collectionId"] != f.open.Id {
		t.Fatalf("unexpected update %v", updated)
	}
	if f.templateEvents(t, "templates.update", id) != 1 {
		t.Fatal("expected a templates.update event")
	}
	admin.Post("/api/templates.update", map[string]any{"id": id, "title": strings.Repeat("a", 101)}).Expect(t, http.StatusBadRequest)

	// Members manage the templates of a collection they can edit when its
	// templateManagement allows.
	member.Post("/api/templates.update", map[string]any{"id": id, "title": "Weekly sync"}).Expect(t, http.StatusForbidden)
	f.allowMemberTemplates(t)
	member.Post("/api/templates.update", map[string]any{"id": id, "title": "Weekly sync"}).Expect(t, http.StatusOK)

	admin.Post("/api/templates.restore", map[string]any{"id": id}).Expect(t, http.StatusForbidden)
	admin.Post("/api/templates.delete", map[string]any{"id": id}).Expect(t, http.StatusOK)
	if f.find(t, "documents", id).GetString("deletedAt") == "" || f.templateEvents(t, "templates.delete", id) != 1 {
		t.Fatal("expected the template deleted with an event")
	}
	admin.Post("/api/templates.info", map[string]any{"id": id}).Expect(t, http.StatusNotFound)
	restored := admin.Post("/api/templates.restore", map[string]any{"id": id}).Expect(t, http.StatusOK).Data()
	if restored["deletedAt"] != nil || f.templateEvents(t, "templates.restore", id) != 1 {
		t.Fatalf("unexpected restore %v", restored)
	}
}

func TestTemplatesDuplicateAndTemplatize(t *testing.T) {
	f := setup(t)
	admin, member := f.as(t, f.admin), f.as(t, f.member)
	f.allowMemberTemplates(t)
	original := admin.Post("/api/templates.create", map[string]any{"title": "Retro", "data": templateData, "collectionId": f.open.Id, "icon": "🔁"}).Expect(t, http.StatusOK).Data()

	copied := member.Post("/api/templates.duplicate", map[string]any{"id": original["id"]}).Expect(t, http.StatusOK).Data()
	if copied["id"] == original["id"] || copied["title"] != "Retro" || copied["collectionId"] != f.open.Id || copied["icon"] != "🔁" ||
		copied["createdBy"].(map[string]any)["id"] != f.member.Id {
		t.Fatalf("unexpected duplicate %v", copied)
	}
	// A null collectionId makes a workspace template, for admins only.
	member.Post("/api/templates.duplicate", map[string]any{"id": original["id"], "collectionId": nil}).Expect(t, http.StatusForbidden)
	workspace := admin.Post("/api/templates.duplicate", map[string]any{"id": original["id"], "collectionId": nil, "title": "Retro (all)"}).Expect(t, http.StatusOK).Data()
	if workspace["collectionId"] != nil || workspace["title"] != "Retro (all)" {
		t.Fatalf("unexpected workspace duplicate %v", workspace)
	}

	// documents.templatize copies a document the actor can update.
	doc := f.doc(t, f.open, f.member, "Plan", map[string]any{"icon": "🗺️", "content": templateData})
	member.Post("/api/documents.templatize", map[string]any{"id": doc.Id}).Expect(t, http.StatusBadRequest)
	member.Post("/api/documents.templatize", map[string]any{"id": doc.Id, "publish": true}).Expect(t, http.StatusForbidden)
	res := member.Post("/api/documents.templatize", map[string]any{"id": doc.Id, "collectionId": f.open.Id, "publish": true}).Expect(t, http.StatusOK)
	tmpl := res.Data()
	if tmpl["title"] != "Plan" || tmpl["icon"] != "🗺️" || tmpl["collectionId"] != f.open.Id || tmpl["publishedAt"] == nil ||
		tmpl["data"].(map[string]any)["content"] == nil {
		t.Fatalf("unexpected template %v", tmpl)
	}
	rec := f.find(t, "documents", tmpl["id"].(string))
	if !rec.GetBool("template") || len(f.tree(t, f.open)) != 1 {
		t.Fatalf("expected a template outside the structure, got %v", rec.PublicExport())
	}
	f.as(t, f.viewer).Post("/api/documents.templatize", map[string]any{"id": doc.Id, "publish": true}).Expect(t, http.StatusForbidden)
}
