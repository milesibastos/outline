package imports

// Mirrors server/queues/tasks/MarkdownAPIImportTask.test.ts.

import (
	"archive/zip"
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestRewriteAttachmentPaths(t *testing.T) {
	ref := func(id, pathInZip string) []manifestItem { return []manifestItem{{ID: id, PathInZip: pathInZip}} }
	signedURL := "https://uploads.slab.com/posts/abc/image.png?Signature=xyz&Expires=123"
	for _, c := range []struct {
		name, markdown string
		attachments    []manifestItem
		want           string
	}{
		{"replaces a direct encoded path with the placeholder", "![alt](My%20Collection/attachments/foo.png)",
			ref("att-1", "My Collection/attachments/foo.png"), "![alt](<<att-1>>)"},
		{"normalizes legacy uploads/ bucket layout", "![x](./uploads/abc/file.png)",
			ref("att-2", "Some Collection/uploads/abc/file.png"), "![x](<<att-2>>)"},
		{"normalizes legacy public/ bucket layout", "![x](./public/abc/file.png)",
			ref("att-3", "Some Collection/public/abc/file.png"), "![x](<<att-3>>)"},
		{"handles arbitrary folder names like attachments/", "![x](./attachments/foo.png)",
			ref("att-4", "Collection/attachments/foo.png"), "![x](<<att-4>>)"},
		{"matches nested attachments folders", "![x](./attachments/sub/bar.png)",
			ref("att-5", "Collection/Doc/attachments/sub/bar.png"), "![x](<<att-5>>)"},
		{"substitutes multiple references in the same document", "![a](./attachments/a.png) and ![b](./attachments/b.png)",
			[]manifestItem{{ID: "id-a", PathInZip: "C/attachments/a.png"}, {ID: "id-b", PathInZip: "C/attachments/b.png"}},
			"![a](<<id-a>>) and ![b](<<id-b>>)"},
		{"is a no-op when no attachments match", "![x](https://example.com/a.png)",
			ref("id-a", "C/attachments/a.png"), "![x](https://example.com/a.png)"},
		{"leaves remote signed URLs untouched", "![x](" + signedURL + ")",
			ref("id-a", "C/attachments/local.png"), "![x](" + signedURL + ")"},
	} {
		if got := rewriteAttachmentPaths(c.markdown, c.attachments); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRewriteInternalLinks(t *testing.T) {
	for _, c := range []struct {
		name, markdown string
		docMap         map[string]string
		want           string
	}{
		{"rewrites a sibling .md link to a placeholder", "see [other](./other.md)",
			map[string]string{"Collection/other.md": "doc-1"}, "see [other](<<doc-1>>)"},
		{"rewrites a nested .md link", "see [child](./sub/child.md)",
			map[string]string{"Collection/sub/child.md": "doc-2"}, "see [child](<<doc-2>>)"},
		{"leaves unresolved .md links untouched", "see [missing](./missing.md)",
			map[string]string{}, "see [missing](./missing.md)"},
		{"ignores non-md links", "see [site](https://example.com)",
			map[string]string{"Collection/parent.md": "doc-self"}, "see [site](https://example.com)"},
		{"decodes encoded path segments before lookup", "see [other](./My%20Doc.md)",
			map[string]string{"Collection/My Doc.md": "doc-3"}, "see [other](<<doc-3>>)"},
		{"rewrites an angle bracketed link to a document with spaces", "see [other](<./My Doc.md>)",
			map[string]string{"Collection/My Doc.md": "doc-4"}, "see [other](<<doc-4>>)"},
		{"rewrites a link carrying a title, keeping the title", `see [other](./other.md "The other one")`,
			map[string]string{"Collection/other.md": "doc-5"}, `see [other](<<doc-5>> "The other one")`},
	} {
		if got := rewriteInternalLinks(c.markdown, "Collection/parent.md", c.docMap, nil); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// Beyond the Node tests: the folder of a linking document may hold a "%".
func TestRewriteInternalLinksKeepsThePercentOfTheDocumentPath(t *testing.T) {
	docMap := map[string]string{"50%25 off/other.md": "doc-1"}
	if got := rewriteInternalLinks("see [other](./other.md)", "50%25 off/parent.md", docMap, nil); got != "see [other](<<doc-1>>)" {
		t.Fatalf("got %q", got)
	}
}

// Beyond the Node tests: only the placeholders of the page's links and
// attachments are replaced, and a link with a title becomes a mention.
func TestRewriteMarkdownReplacesOnlyItsOwnPlaceholders(t *testing.T) {
	code := "```\ncat <<EOF\nx\nEOF\necho y >> log\n```"
	item := markdownPageItem{
		Path:          "C/a.md",
		MarkdownText:  code + "\n\n[b](./b.md \"B\") ![pic](./attachments/pic.png) a << [c](<<x>>)",
		AttachmentMap: []manifestItem{{ID: "att-1", PathInZip: "C/attachments/pic.png"}},
	}
	got := markdownHooks{}.pages(nil, map[string]string{"C/b.md": "doc-b"}).rewriteMarkdown(item)
	if !strings.HasPrefix(got, code) {
		t.Fatalf("the code changed: %q", got)
	}
	if !strings.Contains(got, "@[b](mention://") || !strings.Contains(got, "/document/doc-b)") {
		t.Fatalf("no mention: %q", got)
	}
	if !strings.Contains(got, "![pic](/api/attachments.redirect?id=att-1)") || !strings.Contains(got, "a << [c](<<x>>)") {
		t.Fatalf("got %q", got)
	}
}

// Beyond the Node tests: a "name/" folder before its "name.md" makes the
// same document as the file before the folder.
func TestMarkdownDocumentKeepsTheFilePathOfAFolderBeforeIt(t *testing.T) {
	d := discovery{markdown: map[*zipNode]string{}}
	file := &zipNode{Name: "Parent.md", Title: "Parent", PathInZip: "C/Parent.md"}
	d.markdown[file] = "# Parent"
	child := &zipNode{Name: "Child.md", Title: "Child", PathInZip: "C/Parent/Child.md"}
	folder := &zipNode{Name: "Parent", Title: "Parent", PathInZip: "C/Parent", Children: []*zipNode{child}}
	roots := d.discoverRoots([]*zipNode{{Name: "C", Title: "C", PathInZip: "C", Children: []*zipNode{folder, file}}}, false)
	docs := roots[0].children
	if len(docs) != 1 || docs[0].pathInZip != "C/Parent.md" || docs[0].markdown != "# Parent" || len(docs[0].children) != 1 {
		t.Fatalf("documents = %+v", docs)
	}
	if paths := documentPaths(roots); paths["C/Parent.md"] != docs[0].id {
		t.Fatalf("paths = %v", paths)
	}
}

// Beyond the Node tests: a folder keeps the dots of its name, so that it
// pairs with its file.
func TestMarkdownMergesADottedDocumentWithItsFolder(t *testing.T) {
	f := newTaskFixture(t)
	dest := testutil.Collection(t, f.app, f.admin, "Destination", policy.PermissionReadWrite)
	imp := f.runArchive(t, mdImporter, markdownZip(t,
		[2]string{"Release 1.2/Notes.md", "# Notes\n\nNotes body"},
		[2]string{"Release 1.2.md", "Release body"},
	), importOptions{collectionID: dest.Id})

	docs := f.imported(t, imp)
	release, notes := docs["Release 1.2"], docs["Notes"]
	if len(docs) != 2 || release == nil || notes == nil || notes.GetString("parentDocumentId") != release.Id {
		t.Fatalf("documents = %v", docs)
	}
}

// processMarkdown runs the Markdown processor's imports.processed.
func (f *taskFixture) processMarkdown(t *testing.T, imp *core.Record) {
	t.Helper()
	r := &runner{im: mdImporter, deps: f.deps}
	ev := events.Event{Name: "imports.processed", ModelID: imp.Id, TeamID: f.team.Id, ActorID: f.admin.Id, IP: "127.0.0.1"}
	if err := r.process(context.Background(), f.app, ev); err != nil {
		t.Fatal(err)
	}
}

// emptyPage is a page task's output with the title and an empty document.
func emptyPage(externalID, title string) map[string]any {
	return map[string]any{"externalId": externalID, "title": title, "content": map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph"}}}}
}

func TestMarkdownProcessorCollapsesASyntheticRootIntoTheDestination(t *testing.T) {
	f := newTaskFixture(t)
	dest := testutil.Collection(t, f.app, f.admin, "Destination", policy.PermissionReadWrite)
	rootID, docA, docB := uuid.NewString(), uuid.NewString(), uuid.NewString()
	imp := f.imp(t, map[string]any{
		"service": "markdown", "outlineCollectionId": dest.Id, "state": policy.ImportProcessed,
		"input":   []any{map[string]any{"externalId": rootID, "synthetic": true}},
		"scratch": map[string]any{"storageKey": "fixture-key"},
	})
	testutil.Save(t, f.app, TasksCollection, map[string]any{
		"state": taskCompleted, "phase": phasePage, "importId": imp.Id,
		"input": []any{
			map[string]any{"externalId": rootID},
			map[string]any{"externalId": docA, "rootExternalId": rootID},
			map[string]any{"externalId": docB, "rootExternalId": rootID},
		},
		"output": []any{emptyPage(rootID, "Documents"), emptyPage(docA, "Loose A"), emptyPage(docB, "Loose B")},
	})
	f.processMarkdown(t, imp)

	if cs := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id}); len(cs) != 0 {
		t.Fatalf("collections = %d", len(cs))
	}
	docs := f.imported(t, imp)
	if len(docs) != 2 || docs["Loose A"] == nil || docs["Loose B"] == nil {
		t.Fatalf("documents = %v", docs)
	}
	for _, d := range docs {
		if d.GetString("outlineCollectionId") != dest.Id || d.GetString("parentDocumentId") != "" {
			t.Fatalf("%s: collection %q, parent %q", d.GetString("title"), d.GetString("outlineCollectionId"), d.GetString("parentDocumentId"))
		}
	}
}

func TestMarkdownProcessorReadsLegacyCollectionExternalID(t *testing.T) {
	f := newTaskFixture(t)
	rootID, docID := uuid.NewString(), uuid.NewString()
	imp := f.imp(t, map[string]any{
		"service": "markdown", "state": policy.ImportProcessed,
		"input":   []any{map[string]any{"externalId": rootID}},
		"scratch": map[string]any{"storageKey": "fixture-key"},
	})
	testutil.Save(t, f.app, TasksCollection, map[string]any{
		"state": taskCompleted, "phase": phasePage, "importId": imp.Id,
		"input":  []any{map[string]any{"externalId": rootID}, map[string]any{"externalId": docID, "collectionExternalId": rootID}},
		"output": []any{emptyPage(rootID, "Legacy"), emptyPage(docID, "Legacy doc")},
	})
	f.processMarkdown(t, imp)

	cs := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id})
	doc := f.imported(t, imp)["Legacy doc"]
	if len(cs) != 1 || doc == nil || doc.GetString("outlineCollectionId") != cs[0].Id {
		t.Fatalf("collections %d, document %v", len(cs), doc)
	}
}

// markdownZip zips the files, in the order given.
func markdownZip(t *testing.T, files ...[2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, file := range files {
		fw, err := w.Create(file[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(file[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// documentExport is an archive with the layout of a document export.
func documentExport(t *testing.T) []byte {
	return markdownZip(t,
		[2]string{"Parent.md", "# Parent\n\nParent body\n\n![pic](Parent/attachments/pic.png)\n"},
		[2]string{"Parent/Child.md", "# Child\n\n[up](../Parent.md)"},
		[2]string{"Parent/attachments/pic.png", "pixels"},
	)
}

func TestMarkdownMergesADocumentWithItsFolderInACollection(t *testing.T) {
	f := newTaskFixture(t)
	dest := testutil.Collection(t, f.app, f.admin, "Destination", policy.PermissionReadWrite)
	imp := f.runArchive(t, mdImporter, documentExport(t), importOptions{collectionID: dest.Id})

	if cs := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id}); len(cs) != 0 {
		t.Fatalf("collections = %d", len(cs))
	}
	docs := f.imported(t, imp)
	parent, child := docs["Parent"], docs["Child"]
	if len(docs) != 2 || parent == nil || child == nil {
		t.Fatalf("documents = %v", docs)
	}
	if parent.GetString("parentDocumentId") != "" || !strings.Contains(parent.GetString("text"), "Parent body") {
		t.Fatalf("parent: parent %q, text %q", parent.GetString("parentDocumentId"), parent.GetString("text"))
	}
	if child.GetString("parentDocumentId") != parent.Id || !strings.Contains(child.GetString("text"), "/doc/"+parent.Id) {
		t.Fatalf("child: parent %q, text %q", child.GetString("parentDocumentId"), child.GetString("text"))
	}

	// The image points at the attachment created from the zip.
	_, id, _ := strings.Cut(parent.GetString("text"), "/api/attachments.redirect?id=")
	a, err := f.app.FindRecordById("attachments", strings.TrimSuffix(id, ")"))
	if err != nil || a.GetInt("size") != len("pixels") || a.GetString("contentType") != "image/png" {
		t.Fatalf("attachment of %q: %v %v", parent.GetString("text"), a, err)
	}
}

func TestMarkdownMergesADocumentWithItsFolderUnderADocument(t *testing.T) {
	f := newTaskFixture(t)
	collection := testutil.Collection(t, f.app, f.admin, "Collection", policy.PermissionReadWrite)
	dest := testutil.Document(t, f.app, collection, f.admin, "Destination", nil)
	imp := f.runArchive(t, mdImporter, documentExport(t), importOptions{documentID: dest.Id})

	docs := f.imported(t, imp)
	parent, child := docs["Parent"], docs["Child"]
	if len(docs) != 2 || parent == nil || child == nil {
		t.Fatalf("documents = %v", docs)
	}
	if parent.GetString("parentDocumentId") != dest.Id || child.GetString("parentDocumentId") != parent.Id {
		t.Fatalf("parents: %q, %q", parent.GetString("parentDocumentId"), child.GetString("parentDocumentId"))
	}
}

func TestMarkdownUsesTheFileAsTheCollectionOverview(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.runArchive(t, mdImporter, documentExport(t), importOptions{})

	cs := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id})
	if len(cs) != 1 || cs[0].GetString("name") != "Parent" {
		t.Fatalf("collections = %v", cs)
	}
	description := cs[0].GetString("description")
	if !strings.Contains(description, "Parent body") || strings.Contains(description, "# Parent") ||
		!strings.Contains(description, "/api/attachments.redirect") {
		t.Fatalf("description = %q", description)
	}
	docs := f.imported(t, imp)
	child := docs["Child"]
	if len(docs) != 1 || child == nil {
		t.Fatalf("documents = %v", docs)
	}
	if child.GetString("outlineCollectionId") != cs[0].Id || child.GetString("parentDocumentId") != "" ||
		!strings.Contains(child.GetString("text"), cs[0].Id) {
		t.Fatalf("child: collection %q, parent %q, text %q", child.GetString("outlineCollectionId"), child.GetString("parentDocumentId"), child.GetString("text"))
	}
}

func TestMarkdownKeepsAFileWithoutAFolderInTheFallbackCollection(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.runArchive(t, mdImporter, markdownZip(t,
		[2]string{"Loose.md", "# Loose\n\nLoose body"},
		[2]string{"Parent/Child.md", "# Child\n\nChild body"},
	), importOptions{})

	var names []string
	var parent *core.Record
	for _, c := range f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id}) {
		names = append(names, c.GetString("name"))
		if c.GetString("name") == "Parent" {
			parent = c
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Documents", "Parent"}) || parent.GetString("description") != "" {
		t.Fatalf("collections = %v", names)
	}
	docs := f.imported(t, imp)
	if len(docs) != 2 || docs["Child"] == nil || docs["Loose"] == nil {
		t.Fatalf("documents = %v", docs)
	}
}

func TestMarkdownDownloadsOnlyRemoteAndBase64Attachments(t *testing.T) {
	f := newTaskFixture(t)
	remote, base64 := "https://example.com/remote.png", "data:image/png;base64,cGl4ZWxz"
	imp := f.runArchive(t, mdImporter, markdownZip(t, [2]string{"Images.md", strings.Join([]string{
		"# Images", "![missing](missing_assets/photo.png)", "![remote](" + remote + ")", "![inline](" + base64 + ")",
	}, "\n\n")}), importOptions{})

	doc := f.imported(t, imp)["Images"]
	if doc == nil || !strings.Contains(doc.GetString("text"), "missing_assets/photo.png") {
		t.Fatalf("document = %v", doc)
	}
	uploads := f.jobs.Named(uploadTask)
	if len(uploads) != 1 {
		t.Fatalf("upload jobs = %d", len(uploads))
	}
	var urls []string
	for _, item := range uploads[0].([]uploadItem) {
		urls = append(urls, item.URL)
	}
	slices.Sort(urls)
	if !slices.Equal(urls, []string{base64, remote}) {
		t.Fatalf("urls = %v", urls)
	}
}

func TestMarkdownDeletesTheChildrenOfAnArchivedDocument(t *testing.T) {
	f := newTaskFixture(t)
	dest := testutil.Collection(t, f.app, f.admin, "Destination", policy.PermissionReadWrite)
	imp := f.runArchive(t, mdImporter, documentExport(t), importOptions{collectionID: dest.Id})
	parent := f.imported(t, imp)["Parent"]
	testutil.Set(t, f.app, parent, "archivedAt", types.NowDateTime())

	f.deleteImport(t, imp)
	if docs := f.find(t, "documents", dbx.HashExp{"apiImportId": imp.Id, "deletedAt": ""}); len(docs) != 0 {
		t.Fatalf("documents left = %d", len(docs))
	}
	if f.reload(t, dest).GetString("deletedAt") != "" {
		t.Fatal("the destination was deleted")
	}
}

// Beyond the Node tests: an OKF export imports as markdown does.
func TestOKFImportsAsMarkdown(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.runArchive(t, okfImporter, documentExport(t), importOptions{})
	if imp.GetString("state") != policy.ImportCompleted {
		t.Fatalf("state = %q, error %q", imp.GetString("state"), imp.GetString("error"))
	}
	if docs := f.imported(t, imp); len(docs) != 1 || docs["Child"] == nil {
		t.Fatalf("documents = %v", docs)
	}
}
