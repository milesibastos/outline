package documents_test

import (
	"context"
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// template saves a workspace template by the admin, with its text as
// content.
func (f *fixture) template(t *testing.T, title, text string, extra map[string]any) *core.Record {
	t.Helper()
	data, err := f.stub.MarkdownToProsemirror(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{"template": true, "text": text, "content": data}
	for k, v := range extra {
		fields[k] = v
	}
	return f.doc(t, nil, f.admin, title, fields)
}

// These port the documents.create tests with templateId from
// server/routes/api/documents/documents.test.ts. The stub fills {date} in
// as "<language> date" where the sidecar formats it with Intl.

func TestCreateFromTemplateReplacesVariables(t *testing.T) {
	f := setup(t)
	f.member.Set("language", "pt_BR")
	if err := f.app.Save(f.member); err != nil {
		t.Fatal(err)
	}
	template := f.template(t, "Notes {date}", "This document was created by {author} on {date}", map[string]any{"icon": "📝", "color": "#FF0000", "fullWidth": true})

	data := f.as(t, f.member).Post("/api/documents.create", map[string]any{"templateId": template.Id}).Expect(t, http.StatusOK).Data()
	name := f.member.GetString("name")
	if data["title"] != "Notes pt_BR date" || data["text"] != "This document was created by "+name+" on pt_BR date" {
		t.Fatalf("unexpected document %v", data)
	}
	if data["templateId"] != template.Id || data["icon"] != "📝" || data["color"] != "#FF0000" || data["fullWidth"] != true {
		t.Fatalf("expected the template's id, icon, color and fullWidth: %v", data)
	}

	// The template itself is unchanged.
	if got := f.find(t, "documents", template.Id).GetString("text"); got != "This document was created by {author} on {date}" {
		t.Fatalf("template changed to %q", got)
	}

	// Sent fields win over the template's.
	data = f.as(t, f.member).Post("/api/documents.create", map[string]any{"templateId": template.Id, "icon": "🚀", "fullWidth": false}).Expect(t, http.StatusOK).Data()
	if data["icon"] != "🚀" || data["color"] != "#FF0000" || data["fullWidth"] != false {
		t.Fatalf("unexpected fields %v", data)
	}
}

func TestCreateFromTemplateTitle(t *testing.T) {
	f := setup(t)
	template := f.template(t, "template title", "template text", nil)
	member := f.as(t, f.member)

	// "should use template title when doc is created using a template and
	// title is not explicitly passed"
	data := member.Post("/api/documents.create", map[string]any{"templateId": template.Id}).Expect(t, http.StatusOK).Data()
	if data["title"] != "template title" {
		t.Fatalf("title %v", data["title"])
	}

	// "should override template title when doc title is explicitly passed"
	data = member.Post("/api/documents.create", map[string]any{"templateId": template.Id, "title": "doc title"}).Expect(t, http.StatusOK).Data()
	if data["title"] != "doc title" || data["text"] != "template text" {
		t.Fatalf("unexpected document %v", data)
	}

	// "should override template text when doc text is explicitly passed",
	// keeping the template's title.
	data = member.Post("/api/documents.create", map[string]any{"templateId": template.Id, "text": "doc text"}).Expect(t, http.StatusOK).Data()
	if data["text"] != "doc text" || data["title"] != "template title" {
		t.Fatalf("unexpected document %v", data)
	}

	// With text sent, only the template's title is filled in: its content,
	// which the stub cannot read, is not converted.
	unreadable := f.template(t, "unreadable {author}", "", map[string]any{"content": `{"type":"doc","content":"unreadable"}`})
	data = member.Post("/api/documents.create", map[string]any{"templateId": unreadable.Id, "text": "doc text"}).Expect(t, http.StatusOK).Data()
	if data["text"] != "doc text" || data["title"] != "unreadable "+f.member.GetString("name") {
		t.Fatalf("unexpected document %v", data)
	}
}

func TestCreateFromTemplateNeedsRead(t *testing.T) {
	f := setup(t)

	// A template in a collection the member cannot read.
	hidden := f.template(t, "Hidden", "secret", map[string]any{"outlineCollectionId": f.closed.Id})
	f.as(t, f.member).Post("/api/documents.create", map[string]any{"templateId": hidden.Id}).Expect(t, http.StatusForbidden)

	// A deleted template is gone.
	deleted := f.template(t, "Deleted", "gone", map[string]any{"deletedAt": "2026-01-01 00:00:00.000Z"})
	f.as(t, f.member).Post("/api/documents.create", map[string]any{"templateId": deleted.Id}).Expect(t, http.StatusForbidden)
}
