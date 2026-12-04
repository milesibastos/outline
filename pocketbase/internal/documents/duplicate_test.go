package documents_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// paragraphs is ProseMirror content: a paragraph of each text, where a
// text starting with "/doc/" is a link to itself and one starting with
// "comment:" has a comment mark.
func paragraphs(texts ...string) map[string]any {
	var nodes []any
	for _, text := range texts {
		node := map[string]any{"type": "text", "text": text}
		switch {
		case strings.HasPrefix(text, "/doc/"):
			node["marks"] = []any{map[string]any{"type": "link", "attrs": map[string]any{"href": text}}}
		case strings.HasPrefix(text, "comment:"):
			node["marks"] = []any{map[string]any{"type": "comment", "attrs": map[string]any{"id": "c1"}}}
		}
		nodes = append(nodes, map[string]any{"type": "paragraph", "content": []any{node}})
	}
	return map[string]any{"type": "doc", "content": nodes}
}

// duplicates returns the documents of a documents.duplicate response.
func duplicates(res testutil.Response) []map[string]any {
	items, _ := res.Data()["documents"].([]any)
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i], _ = it.(map[string]any)
	}
	return out
}

func TestDuplicate(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	original := f.doc(t, f.open, f.member, "Original", map[string]any{"icon": "👋", "fullWidth": true})
	first := f.doc(t, f.open, f.member, "First", map[string]any{"parentDocumentId": original.Id})
	f.doc(t, f.open, f.member, "Second", map[string]any{"parentDocumentId": original.Id})
	f.doc(t, f.open, f.member, "My draft", map[string]any{"parentDocumentId": original.Id, "publishedAt": ""})
	f.doc(t, f.open, f.other, "Their draft", map[string]any{"parentDocumentId": original.Id, "publishedAt": ""})
	f.doc(t, f.open, f.member, "Archived", map[string]any{"parentDocumentId": original.Id, "archivedAt": types.NowDateTime()})
	// Links to a document being duplicated point at its copy, others stay.
	withField(original, "content", paragraphs("/doc/first-"+first.GetString("urlId"), "/doc/elsewhere-0123456789", "comment: kept text"))
	if err := f.app.Save(original); err != nil {
		t.Fatal(err)
	}
	// New documents go first, so the structure orders Second before First,
	// unlike their rows.
	if got := f.tree(t, f.open)[0].Children; len(got) != 2 || got[0].Title != "Second" {
		t.Fatalf("unexpected structure %+v", got)
	}

	res := member.Post("/api/documents.duplicate", map[string]any{"id": original.Id, "title": "Copy", "recursive": true}).Expect(t, http.StatusOK)
	docs := duplicates(res)
	if len(docs) != 4 || len(res.JSON["policies"].([]any)) != 4 {
		t.Fatalf("expected 4 duplicates with policies, got %v", res.JSON)
	}
	copied := docs[0]
	if copied["title"] != "Copy" || copied["icon"] != "👋" || copied["fullWidth"] != true || copied["publishedAt"] == nil {
		t.Fatalf("unexpected duplicate %v", copied)
	}
	if got := titles(docs[1:]); !slices.Contains(got, "My draft") || slices.Contains(got, "Their draft") || slices.Contains(got, "Archived") {
		t.Fatalf("unexpected duplicated children %v", got)
	}

	dup := f.find(t, "documents", copied["id"].(string))
	var meta map[string]any
	_ = dup.UnmarshalJSONField("sourceMetadata", &meta)
	if meta["originalDocumentId"] != original.Id || dup.GetString("outlineCollectionId") != f.open.Id {
		t.Fatalf("unexpected duplicate record %v", dup.PublicExport())
	}
	firstCopy, err := f.app.FindFirstRecordByFilter("documents", "parentDocumentId = {:p} && title = 'First'", dbx.Params{"p": dup.Id})
	if err != nil {
		t.Fatal(err)
	}
	body := dup.GetString("content")
	if !strings.Contains(body, "/doc/first-"+firstCopy.GetString("urlId")) || !strings.Contains(body, "/doc/elsewhere-0123456789") ||
		strings.Contains(body, "comment\"") || !strings.Contains(body, "kept text") {
		t.Fatalf("unexpected duplicate content %s", body)
	}
	if !strings.Contains(dup.GetString("text"), "kept text") {
		t.Fatalf("expected the duplicate's text, got %q", dup.GetString("text"))
	}

	// The copy goes first, with its children in the original's order.
	nodes := f.tree(t, f.open)
	if nodes[0].ID != dup.Id {
		t.Fatalf("expected the copy first in the structure, got %+v", nodes)
	}
	var childTitles []string
	for _, n := range nodes[0].Children {
		childTitles = append(childTitles, n.Title)
	}
	if !slices.Equal(childTitles, []string{"Second", "First", "My draft"}) {
		t.Fatalf("unexpected children order %v", childTitles)
	}
	if f.events(t, "documents.create", dup.Id) != 1 || f.events(t, "documents.publish", dup.Id) != 1 {
		t.Fatal("expected documents.create and documents.publish events")
	}

	// Without recursive, a draft stays a draft unless publish is sent.
	draft := f.doc(t, f.open, f.member, "Draft", map[string]any{"publishedAt": ""})
	docs = duplicates(member.Post("/api/documents.duplicate", map[string]any{"id": draft.Id}).Expect(t, http.StatusOK))
	if d := docs[0]; len(docs) != 1 || d["title"] != "Draft" || d["publishedAt"] != nil {
		t.Fatalf("unexpected draft duplicate %v", docs)
	}

	// documentDuplicator publishes through documentCreator, silently: the
	// copy reads as created, not updated, in the response and as stored.
	f.slowUpdates(t)
	docs = duplicates(member.Post("/api/documents.duplicate", map[string]any{"id": draft.Id, "publish": true}).Expect(t, http.StatusOK))
	if d := docs[0]; d["publishedAt"] == nil || d["updatedAt"] != d["createdAt"] {
		t.Fatalf("expected a published duplicate with its creation updatedAt, got %v", docs)
	}
	if stored := f.find(t, "documents", docs[0]["id"].(string)); !stored.GetDateTime("updatedAt").Equal(stored.GetDateTime("createdAt")) {
		t.Fatalf("stored duplicate = %v", stored.PublicExport())
	}
}

func TestDuplicateDestination(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	doc := f.doc(t, f.open, f.member, "Doc", nil)
	parent := f.doc(t, f.open, f.member, "Parent", nil)
	draft := f.doc(t, f.open, f.member, "Draft parent", map[string]any{"publishedAt": ""})

	// Under a parent, in the parent's collection.
	docs := duplicates(member.Post("/api/documents.duplicate", map[string]any{"id": doc.Id, "parentDocumentId": parent.Id}).Expect(t, http.StatusOK))
	if d := docs[0]; d["parentDocumentId"] != parent.Id || d["collectionId"] != f.open.Id {
		t.Fatalf("unexpected nested duplicate %v", d)
	}
	member.Post("/api/documents.duplicate", map[string]any{"id": doc.Id, "parentDocumentId": draft.Id}).Expect(t, http.StatusBadRequest)
	member.Post("/api/documents.duplicate", map[string]any{"id": doc.Id, "parentDocumentId": parent.Id, "collectionId": f.closed.Id}).Expect(t, http.StatusBadRequest)

	// Another collection needs createDocument there.
	member.Post("/api/documents.duplicate", map[string]any{"id": doc.Id, "collectionId": f.closed.Id}).Expect(t, http.StatusForbidden)
	docs = duplicates(f.as(t, f.admin).Post("/api/documents.duplicate", map[string]any{"id": doc.Id, "collectionId": f.closed.Id}).Expect(t, http.StatusOK))
	if d := docs[0]; d["collectionId"] != f.closed.Id {
		t.Fatalf("unexpected duplicate in another collection %v", d)
	}

	// Readers cannot duplicate.
	f.as(t, f.viewer).Post("/api/documents.duplicate", map[string]any{"id": doc.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/documents.duplicate", map[string]any{"id": doc.Id, "publish": "yes"}).Expect(t, http.StatusBadRequest)
}
