package documents

// These tests port server/queues/tasks/ExportMarkdownZipTask.test.ts and
// ExportTextBundleZipTask.test.ts, with the Go server's own checks (HTML,
// a document tree, collection options, the queue) after them. ExportTask's
// tests are in internal/fileoperations.

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

type exportFixture struct {
	app    core.App
	deps   service.Deps
	team   *core.Record
	user   *core.Record
	urlIDs int
}

func newExportFixture(t *testing.T) *exportFixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	cfg := files.Config{SecretKey: "secret", URL: "https://outline.test", KeyPrefix: "outline"}
	f := &exportFixture{app: app}
	f.deps = service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}, Events: &testutil.Events{}, Files: &cfg}.WithDefaults(app)
	f.deps.Auth.URL = cfg.URL
	f.team = testutil.Team(t, app, "Acme")
	f.user = testutil.User(t, app, f.team, "ana@acme.test", "admin")
	return f
}

// collection creates a collection every member can read.
func (f *exportFixture) collection(t *testing.T, name string) *core.Record {
	t.Helper()
	f.urlIDs++
	return testutil.Save(t, f.app, "collections", map[string]any{
		"name": name, "urlId": fmt.Sprintf("col%07d", f.urlIDs), "teamId": f.team.Id,
		"createdById": f.user.Id, "permission": "read_write",
	})
}

// doc creates a published document in c whose text is paragraphs. A
// paragraph that is an attachment URL links to it.
func (f *exportFixture) doc(t *testing.T, c *core.Record, title string, paragraphs ...string) *core.Record {
	t.Helper()
	f.urlIDs++
	nodes := []any{}
	for _, p := range paragraphs {
		text := map[string]any{"type": "text", "text": p}

		// Attachments are found by their links, and the stub sidecar
		// writes the text, so the URL is both.
		if strings.HasPrefix(p, "/api/attachments.redirect") {
			text["marks"] = []any{map[string]any{"type": "link", "attrs": map[string]any{"href": p}}}
		}
		nodes = append(nodes, map[string]any{"type": "paragraph", "content": []any{text}})
	}
	return testutil.Save(t, f.app, "documents", map[string]any{
		"title": title, "urlId": fmt.Sprintf("doc%07d", f.urlIDs), "teamId": f.team.Id,
		"outlineCollectionId": c.Id, "createdById": f.user.Id, "lastModifiedById": f.user.Id,
		"publishedAt": types.NowDateTime(), "content": map[string]any{"type": "doc", "content": nodes},
	})
}

// node is a document's node in its collection's structure.
func node(d *core.Record, children ...Node) Node {
	return shallowNode(d, children)
}

// structure stores the collection's documentStructure, as
// addDocumentToStructure would.
func (f *exportFixture) structure(t *testing.T, c *core.Record, nodes ...Node) {
	t.Helper()
	c.Set("documentStructure", nodes)
	if err := f.app.Save(c); err != nil {
		t.Fatal(err)
	}
}

// attachment saves an image attachment of the team, with its file unless
// data is nil.
func (f *exportFixture) attachment(t *testing.T, name string, data []byte) *core.Record {
	t.Helper()
	f.urlIDs++
	id := fmt.Sprintf("0b4f1c1e-0000-4000-8000-%012d", f.urlIDs)
	key := "uploads/" + f.user.Id + "/" + id + "/" + name
	a := testutil.Save(t, f.app, "attachments", map[string]any{
		"id": id, "teamId": f.team.Id, "userId": f.user.Id, "key": key,
		"contentType": "image/png", "size": len(data), "acl": "private",
	})
	if data != nil {
		if err := f.deps.Storage.Store(key, data); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

// fileOperation saves an export of the given format, as buildFileOperation
// does, with extra columns.
func (f *exportFixture) fileOperation(t *testing.T, format string, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{
		"type": "export", "state": "creating", "format": format,
		"key": "uploads/" + f.team.Id + "/export.zip", "size": 0,
		"userId": f.user.Id, "teamId": f.team.Id,
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "file_operations", data)
}

// collectionOp saves an export of the collection.
func (f *exportFixture) collectionOp(t *testing.T, c *core.Record, format string) *core.Record {
	return f.fileOperation(t, format, map[string]any{"outlineCollectionId": c.Id})
}

// export runs the writer of the operation's format and returns the
// archive's entries and their comments.
func (f *exportFixture) export(t *testing.T, op *core.Record) (map[string]string, map[string]string, error) {
	t.Helper()
	return f.exportAs(t, op, f.user)
}

// exportAs runs the writer of the operation's format as user.
func (f *exportFixture) exportAs(t *testing.T, op, user *core.Record) (map[string]string, map[string]string, error) {
	t.Helper()
	var buf bytes.Buffer
	if err := ExportWriters(f.deps)[op.GetString("format")](context.Background(), f.app, op, user, &buf); err != nil {
		return nil, nil, err
	}
	entries, comments := unzip(t, buf.Bytes())
	return entries, comments, nil
}

// exportCollection is ExportTask.exportCollections for one collection.
func (f *exportFixture) exportCollection(t *testing.T, c *core.Record, format string) map[string]string {
	t.Helper()
	entries, _, err := f.export(t, f.collectionOp(t, c, format))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// unzip returns the entries of an archive and their comments.
func unzip(t *testing.T, data []byte) (map[string]string, map[string]string) {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	entries, comments := map[string]string{}, map[string]string{}
	for _, file := range z.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		entries[file.Name] = string(b)
		comments[file.Name] = file.Comment
	}
	return entries, comments
}

// wantEntries fails the test unless the archive has exactly the entries.
func wantEntries(t *testing.T, entries map[string]string, want ...string) {
	t.Helper()
	if got := slices.Sorted(maps.Keys(entries)); !slices.Equal(got, want) {
		t.Fatalf("unexpected entries %v", got)
	}
}

// --- ExportMarkdownZipTask --------------------------------------------------

func TestExportMarkdownZipNoDuplicates(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	one, two := f.doc(t, c, "Test1"), f.doc(t, c, "Test2")
	f.structure(t, c, node(one), node(two))

	// should not duplicate documents in the zip file
	entries := f.exportCollection(t, c, "outline-markdown")
	wantEntries(t, entries, "Docs/Test1.md", "Docs/Test2.md")

	// Documents with the same title get their own paths.
	same := f.doc(t, c, "Test1")
	f.structure(t, c, node(one), node(two), node(same))
	wantEntries(t, f.exportCollection(t, c, "outline-markdown"), "Docs/Test1 (1).md", "Docs/Test1.md", "Docs/Test2.md")
}

func TestExportMarkdownZipStreamsAttachments(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	a := f.attachment(t, "image.png", []byte("image-bytes"))
	d := f.doc(t, c, "Test", files.RedirectURL(a.Id))
	f.structure(t, c, node(d))

	// should stream attachment contents into the zip file
	entries := f.exportCollection(t, c, "outline-markdown")
	if got := entries["Docs/"+a.GetString("key")]; got != "image-bytes" {
		t.Fatalf("unexpected attachment entry %q in %v", got, slices.Sorted(maps.Keys(entries)))
	}
	if text := entries["Docs/Test.md"]; !strings.Contains(text, a.GetString("key")) || strings.Contains(text, files.RedirectURL(a.Id)) {
		t.Fatalf("the attachment is not referenced by its path: %q", text)
	}
}

func TestExportMarkdownZipUnreadableAttachment(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	a := f.attachment(t, "image.png", nil)
	d := f.doc(t, c, "Test", files.RedirectURL(a.Id))
	f.structure(t, c, node(d))

	// A symlink to itself where the file should be cannot be read.
	file := filepath.Join(f.app.DataDir(), "storage", f.deps.Files.KeyPrefix, a.GetString("key"))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, file); err != nil {
		t.Fatal(err)
	}

	// should fail the export when an attachment cannot be read
	_, _, err := f.export(t, f.collectionOp(t, c, "outline-markdown"))
	if err == nil || !strings.Contains(err.Error(), "too many levels of symbolic links") {
		t.Fatalf("unexpected error %v", err)
	}

	// should fail the export when an attachment read is interrupted: here,
	// when the job is cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	op := f.collectionOp(t, c, "outline-markdown")
	if err := exportTree(ctx, f.app, f.deps, op, f.user, "outline-markdown", io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestExportMarkdownZipMissingAttachment(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	a := f.attachment(t, "image.png", nil)
	d := f.doc(t, c, "Test", files.RedirectURL(a.Id))
	f.structure(t, c, node(d))

	// should write an empty entry when an attachment is missing from storage
	entries := f.exportCollection(t, c, "outline-markdown")
	if got, ok := entries["Docs/"+a.GetString("key")]; !ok || got != "" {
		t.Fatalf("unexpected attachment entry %q in %v", got, slices.Sorted(maps.Keys(entries)))
	}
}

// --- ExportTextBundleZipTask ------------------------------------------------

func TestExportTextBundleZipLayout(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	parent := f.doc(t, c, "Parent")
	child := f.doc(t, c, "Child")
	f.structure(t, c, node(parent, node(child)))

	// should write each document as a TextBundle directory
	entries := f.exportCollection(t, c, "textbundle")
	want := []string{
		"Docs/Parent.textbundle/info.json",
		"Docs/Parent.textbundle/text.markdown",
		"Docs/Parent/Child.textbundle/info.json",
		"Docs/Parent/Child.textbundle/text.markdown",
	}
	wantEntries(t, entries, want...)

	// should declare the bundle as markdown in info.json
	var info map[string]any
	if err := json.Unmarshal([]byte(entries["Docs/Parent.textbundle/info.json"]), &info); err != nil {
		t.Fatal(err)
	}
	if info["version"] != float64(2) || info["type"] != "net.daringfireball.markdown" || info["transient"] != false {
		t.Fatalf("unexpected info %v", info)
	}
}

func TestExportTextBundleZipAssets(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	a := f.attachment(t, "image.png", []byte("image-bytes"))
	d := f.doc(t, c, "Test", files.RedirectURL(a.Id))
	f.structure(t, c, node(d))

	// should write attachments into the bundle's assets folder
	entries := f.exportCollection(t, c, "textbundle")
	bundle := "Docs/Test.textbundle"
	if got := entries[bundle+"/assets/image.png"]; got != "image-bytes" {
		t.Fatalf("unexpected asset %q in %v", got, slices.Sorted(maps.Keys(entries)))
	}
	text := entries[bundle+"/text.markdown"]
	if !strings.Contains(text, "assets/image.png") || strings.Contains(text, files.RedirectURL(a.Id)) {
		t.Fatalf("the asset is not referenced relative to the text: %q", text)
	}
}

func TestExportTextBundleZipLinks(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	target := f.doc(t, c, "Target")
	source := f.doc(t, c, "Source", "See "+urls.DocumentPath("Target", target.GetString("urlId")))
	f.structure(t, c, node(target), node(source))

	// should link between documents relative to the text file
	text := f.exportCollection(t, c, "textbundle")["Docs/Source.textbundle/text.markdown"]
	if !strings.Contains(text, "../Target.textbundle") || strings.Contains(text, "/doc/") {
		t.Fatalf("unexpected text %q", text)
	}
}

// --- The Go server's own checks ---------------------------------------------

func TestExportHTMLZip(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	small := f.attachment(t, "small.png", []byte("tiny"))
	twice := f.attachment(t, "twice.png", []byte("twice"))
	other := f.doc(t, c, "Other")
	d := f.doc(t, c, "Page", files.RedirectURL(small.Id), files.RedirectURL(twice.Id), files.RedirectURL(twice.Id),
		"/doc/"+other.Id)
	f.structure(t, c, node(d), node(other))

	entries := f.exportCollection(t, c, "html")
	html := entries["Docs/Page.html"]

	// A small image referenced once is inlined, one referenced twice is
	// written beside the page, and links point at the exported pages, also
	// in the /doc/<id> form imported documents use.
	if !strings.Contains(html, "data:image/png;base64,dGlueQ==") || strings.Contains(html, files.RedirectURL(small.Id)) {
		t.Fatalf("the small image is not inlined: %q", html)
	}
	if entries["Docs/"+twice.GetString("key")] != "twice" || !strings.Contains(html, twice.GetString("key")) {
		t.Fatalf("the image is not beside the page: %v", slices.Sorted(maps.Keys(entries)))
	}
	if _, ok := entries["Docs/"+small.GetString("key")]; ok {
		t.Fatal("an inlined image is also written to the archive")
	}
	if !strings.Contains(html, "./Other.html") || strings.Contains(html, "/doc/") {
		t.Fatalf("unexpected links in %q", html)
	}
}

func TestExportDocumentTree(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	root := f.doc(t, c, "Root Page")
	child := f.doc(t, c, "Child", "Up to "+urls.DocumentPath("Root Page", root.GetString("urlId")))
	sibling := f.doc(t, c, "Sibling")
	f.structure(t, c, node(root, node(child)), node(sibling))

	op := f.fileOperation(t, "outline-markdown", map[string]any{"documentId": root.Id})
	entries, comments, err := f.export(t, op)
	if err != nil {
		t.Fatal(err)
	}

	// The document and its children are exported, not the rest of the
	// collection.
	wantEntries(t, entries, "Root Page.md", "Root Page/Child.md")
	if text := entries["Root Page/Child.md"]; !strings.Contains(text, "Up to ./../Root%20Page.md") {
		t.Fatalf("unexpected text %q", text)
	}

	// Each entry has the document's dates as its comment.
	var dates map[string]string
	if err := json.Unmarshal([]byte(comments["Root Page.md"]), &dates); err != nil {
		t.Fatal(err)
	}
	if dates["createdAt"] != root.GetDateTime("createdAt").Time().UTC().Format("2006-01-02T15:04:05.000Z") || dates["updatedAt"] == "" {
		t.Fatalf("unexpected comment %v", dates)
	}
}

func TestExportCollectionsOptions(t *testing.T) {
	f := newExportFixture(t)
	open := f.collection(t, "Docs")
	private := f.collection(t, "Docs")
	f.set(t, private, "permission", "")
	archived := f.collection(t, "Archived")
	f.set(t, archived, "archivedAt", types.NowDateTime())
	personal := f.collection(t, "Mine")
	f.set(t, personal, "ownerId", f.user.Id)
	for _, c := range []*core.Record{open, private, archived, personal} {
		f.structure(t, c, node(f.doc(t, c, "Page")))
	}

	// A workspace export leaves out archived and personal collections, and
	// private ones unless asked, and collections with the same name get
	// their own directories.
	run := func(options map[string]any) map[string]string {
		entries, _, err := f.export(t, f.fileOperation(t, "outline-markdown", map[string]any{"options": options}))
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}
	wantEntries(t, run(map[string]any{"includePrivate": false}), "Docs/Page.md")
	wantEntries(t, run(map[string]any{"includePrivate": true}), "Docs (1)/Page.md", "Docs/Page.md")

	// Its owner can export a personal collection.
	wantEntries(t, f.exportCollection(t, personal, "outline-markdown"), "Mine/Page.md")

	// The attachments of a workspace export that asks for them must fit in
	// MAXIMUM_EXPORT_SIZE. Without the option the size is not checked, as
	// in Outline.
	f.attachment(t, "big.png", make([]byte, 2048))
	f.deps.Files.ExportMaxSize = 1024
	wantEntries(t, run(nil), "Docs/Page.md")
	_, _, err := f.export(t, f.fileOperation(t, "outline-markdown", map[string]any{"options": map[string]any{"includeAttachments": true}}))
	if err == nil || err.Error() != "2 KB of attachments in workspace is larger than maximum export size of 1 KB." {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestExportRunsFromFileOperationsCreate(t *testing.T) {
	f := newExportFixture(t)
	q := jobs.New(f.app, jobs.Config{PollInterval: 10 * time.Millisecond})
	t.Cleanup(q.Stop)
	f.deps.Jobs, f.deps.Events = q, q
	events.Register(f.app, q, "file_operations")
	fileoperations.RegisterTasks(q, f.deps, ExportWriters(f.deps))
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	c := f.collection(t, "Docs")
	f.structure(t, c, node(f.doc(t, c, "Page")))

	// An audited export is created with fileOperations.create, which
	// FileOperationCreatedProcessor turns into the format's task.
	ops, err := f.app.FindCachedCollectionByNameOrId("file_operations")
	if err != nil {
		t.Fatal(err)
	}
	op := core.NewRecord(ops)
	op.Load(map[string]any{
		"type": "export", "state": "creating", "format": "textbundle", "key": "uploads/" + f.team.Id + "/docs.zip",
		"userId": f.user.Id, "teamId": f.team.Id, "outlineCollectionId": c.Id,
	})
	if err := f.app.WithContext(reqctx.WithEvent(context.Background(), reqctx.EventOptions{})).Save(op); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		fresh, err := f.app.FindRecordById("file_operations", op.Id)
		if err != nil {
			t.Fatal(err)
		}
		if fresh.GetString("state") == "complete" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the export did not complete: %v", fresh.PublicExport())
		}
		time.Sleep(10 * time.Millisecond)
	}
	data, err := f.deps.Storage.Read(op.GetString("key"))
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := unzip(t, data)
	wantEntries(t, entries, "Docs/Page.textbundle/info.json", "Docs/Page.textbundle/text.markdown")
}

// --- ExportOKFZipTask -------------------------------------------------------

// set saves the record with the field changed.
func (f *exportFixture) set(t *testing.T, rec *core.Record, field string, value any) {
	t.Helper()
	rec.Set(field, value)
	if err := f.app.Save(rec); err != nil {
		t.Fatal(err)
	}
}

func TestExportOKFZipFrontmatterAndIndex(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	f.set(t, c, "description", "About the collection")
	d := f.doc(t, c, "Test1", "First line of body")
	f.set(t, d, "version", 2)
	f.structure(t, c, node(d))

	// should write frontmatter and a root index
	entries := f.exportCollection(t, c, "okf")
	wantEntries(t, entries, "Docs/Test1.md", "index.md")
	want := "---\n" +
		"type: Document\n" +
		"title: Test1\n" +
		"description: First line of body\n" +
		"resource: https://outline.test" + urls.DocumentPath("Test1", d.GetString("urlId")) + "\n" +
		"status: stable\n" +
		"generated:\n" +
		"  by: human:ana@acme.test\n" +
		"  at: '" + d.GetDateTime("updatedAt").Time().UTC().Format("2006-01-02T15:04:05.000Z") + "'\n" +
		"---\n\n" +
		"# Test1\n\nFirst line of body"
	if got := entries["Docs/Test1.md"]; got != want {
		t.Fatalf("unexpected document\n%s\nwant\n%s", got, want)
	}
	if got := entries["index.md"]; got != "---\nokf_version: '0.2'\n---\n\n# Collections\n\n* [Docs](Docs/) - About the collection\n" {
		t.Fatalf("unexpected index %q", got)
	}
}

func TestExportOKFZipReservedNames(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	f.structure(t, c, node(f.doc(t, c, "index")), node(f.doc(t, c, "LOG")))

	// should not use reserved file names for documents
	wantEntries(t, f.exportCollection(t, c, "okf"), "Docs/LOG (1).md", "Docs/index (1).md", "index.md")
}

func TestExportOKFZipLinks(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	target := f.doc(t, c, "Target")
	source := f.doc(t, c, "Source", "See "+urls.DocumentPath("Target", target.GetString("urlId")))
	f.structure(t, c, node(target), node(source))

	// should rewrite internal links but keep the resource URL
	text := f.exportCollection(t, c, "okf")["Docs/Source.md"]
	if !strings.Contains(text, "resource: https://outline.test"+urls.DocumentPath("Source", source.GetString("urlId"))) {
		t.Fatalf("unexpected frontmatter %q", text)
	}
	if !strings.Contains(text, "See ./Target.md") || strings.Contains(text, urls.DocumentPath("Target", target.GetString("urlId"))) {
		t.Fatalf("unexpected text %q", text)
	}
}

func TestExportOKFZipDocumentTree(t *testing.T) {
	f := newExportFixture(t)
	f.set(t, f.team, "domain", "docs.acme.test")
	c := f.collection(t, "Docs")
	root := f.doc(t, c, "Guide", "Intro", "Summary line")
	child := f.doc(t, c, "Step")
	f.set(t, child, "archivedAt", types.NowDateTime())
	f.structure(t, c, node(root, node(child)))

	entries, _, err := f.export(t, f.fileOperation(t, "okf", map[string]any{"documentId": root.Id}))
	if err != nil {
		t.Fatal(err)
	}

	// A document export lists its root document, described by its summary
	// (the second line without a version), and resources are on the
	// team's custom domain.
	wantEntries(t, entries, "Guide.md", "Guide/Step.md", "index.md")
	if got := entries["index.md"]; got != "---\nokf_version: '0.2'\n---\n\n# Documents\n\n* [Guide](Guide.md) - Summary line\n" {
		t.Fatalf("unexpected index %q", got)
	}
	if text := entries["Guide/Step.md"]; !strings.Contains(text, "resource: https://docs.acme.test/doc/") || !strings.Contains(text, "status: deprecated\n") {
		t.Fatalf("unexpected frontmatter %q", text)
	}
}

// --- ExportJSONTask ---------------------------------------------------------

// exportJSONOf runs ExportJSONTask for the operation and returns the
// collection files, decoded, and metadata.json.
func (f *exportFixture) exportJSONOf(t *testing.T, op, user *core.Record) (map[string]collectionJSON, map[string]any, map[string]string) {
	t.Helper()
	entries, _, err := f.exportAs(t, op, user)
	if err != nil {
		t.Fatal(err)
	}
	collections := map[string]collectionJSON{}
	var metadata map[string]any
	for name, data := range entries {
		switch {
		case name == "metadata.json":
			if err := json.Unmarshal([]byte(data), &metadata); err != nil {
				t.Fatal(err)
			}
		case strings.HasSuffix(name, ".json"):
			var c collectionJSON
			if err := json.Unmarshal([]byte(data), &c); err != nil {
				t.Fatal(err)
			}
			collections[name] = c
		}
	}
	return collections, metadata, entries
}

func TestExportJSONNoAttachments(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	f.set(t, c, "description", "No attachments")
	d := f.doc(t, c, "Page", "No attachments")
	f.structure(t, c, node(d))

	// should not query attachments when no attachment IDs are present: here,
	// the export has none.
	collections, _, entries := f.exportJSONOf(t, f.fileOperation(t, "json", nil), f.user)
	wantEntries(t, entries, "Docs.json", "metadata.json")
	if out := collections["Docs.json"]; len(out.Attachments) != 0 || len(out.Documents) != 1 {
		t.Fatalf("unexpected export %+v", out)
	}
}

func TestExportJSONPersonalCollections(t *testing.T) {
	f := newExportFixture(t)
	other := testutil.User(t, f.app, f.team, "bo@acme.test", "member")
	shared := f.collection(t, "Shared")
	own := f.collection(t, "Mine")
	f.set(t, own, "ownerId", f.user.Id)
	others := f.collection(t, "Theirs")
	f.set(t, others, "ownerId", other.Id)

	// should only export a personal collection to its owner
	exported := func(collectionID string) []string {
		op := f.fileOperation(t, "json", map[string]any{
			"outlineCollectionId": collectionID,
			"options":             map[string]any{"includeAttachments": false, "includePrivate": true},
		})
		var opts exportOptions
		_ = op.UnmarshalJSONField("options", &opts)
		recs, err := exportedCollections(f.app, f.deps, op, f.user, opts)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, r := range recs {
			ids = append(ids, r.Id)
		}
		return ids
	}
	if got := exported(""); !slices.Equal(got, []string{shared.Id}) {
		t.Fatalf("unexpected workspace export %v", got)
	}
	if got := exported(own.Id); !slices.Equal(got, []string{own.Id}) {
		t.Fatalf("unexpected export %v", got)
	}
	if got := exported(others.Id); len(got) != 0 {
		t.Fatalf("unexpected export %v", got)
	}
}

func TestExportJSONEmailVisibility(t *testing.T) {
	for display, visible := range map[string]bool{"none": false, "members": true} {
		t.Run(display, func(t *testing.T) {
			f := newExportFixture(t)
			f.set(t, f.team, "preferences", map[string]any{"emailDisplay": display})
			member := testutil.User(t, f.app, f.team, "member@acme.test", "member")
			c := f.collection(t, "Docs")
			d := f.doc(t, c, "Page")
			f.structure(t, c, node(d))
			op := f.fileOperation(t, "json", map[string]any{"userId": member.Id, "options": map[string]any{"includeAttachments": false}})

			// should respect email visibility for document authors
			collections, _, _ := f.exportJSONOf(t, op, member)
			want := any(nil)
			if visible {
				want = "ana@acme.test"
			}
			if got := collections["Docs.json"].Documents[d.Id]["createdByEmail"]; got != want {
				t.Fatalf("unexpected email %v", got)
			}
		})
	}
}

func TestExportJSONContents(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	twin := f.collection(t, "Docs")
	a := f.attachment(t, "image.png", []byte("image-bytes"))
	parent := f.doc(t, c, "Parent", files.RedirectURL(a.Id))
	child := f.doc(t, c, "Child")
	f.set(t, child, "parentDocumentId", parent.Id)
	f.structure(t, c, node(parent, node(child)))
	f.structure(t, twin, node(f.doc(t, twin, "Other")))

	collections, metadata, entries := f.exportJSONOf(t, f.fileOperation(t, "json", nil), f.user)

	// Collections with the same name get their own files, attachments are
	// written at their keys, and metadata.json says who exported.
	wantEntries(t, entries, "Docs (1).json", "Docs.json", "metadata.json", a.GetString("key"))
	if entries[a.GetString("key")] != "image-bytes" {
		t.Fatal("the attachment was not written")
	}
	out := collections["Docs.json"]
	if out.Collection["id"] != c.Id || out.Collection["url"] != nil || out.Collection["description"] != nil || out.Collection["documentStructure"] == nil || out.Collection["data"] == nil {
		t.Fatalf("unexpected collection %v", out.Collection)
	}
	doc := out.Documents[child.Id]
	if doc["title"] != "Child" || doc["parentDocumentId"] != parent.Id || doc["createdByName"] != "ana@acme.test" || doc["createdByEmail"] != "ana@acme.test" || doc["data"] == nil {
		t.Fatalf("unexpected document %v", doc)
	}
	if att := out.Attachments[a.Id]; att["key"] != a.GetString("key") || att["name"] != "image.png" || att["url"] != nil {
		t.Fatalf("unexpected attachment %v", att)
	}
	if metadata["exportVersion"] != float64(1) || metadata["version"] != service.Version || metadata["createdById"] != f.user.Id || metadata["createdByEmail"] != "ana@acme.test" {
		t.Fatalf("unexpected metadata %v", metadata)
	}

	// A document cannot be exported as JSON.
	err := exportJSON(context.Background(), f.app, f.deps, f.fileOperation(t, "json", map[string]any{"documentId": parent.Id}), f.user, io.Discard)
	if err == nil || err.Error() != "JSON export unsupported for individual document." {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestExportJSONArchivedCollectionAndMissingEmail(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")
	c.Set("archivedById", f.user.Id)
	f.set(t, c, "archivedAt", types.NowDateTime())
	d := f.doc(t, c, "Page")
	f.structure(t, c, node(d))
	f.set(t, f.user, "email", "")

	// Outline presents no archiver for an exported collection, and a user
	// without an email has null.
	collections, metadata, _ := f.exportJSONOf(t, f.collectionOp(t, c, "json"), f.user)
	out := collections["Docs.json"]
	if _, ok := out.Collection["archivedBy"]; ok {
		t.Fatalf("unexpected archivedBy %v", out.Collection["archivedBy"])
	}
	if email, ok := out.Documents[d.Id]["createdByEmail"]; !ok || email != nil {
		t.Fatalf("unexpected document email %v", email)
	}
	if email, ok := metadata["createdByEmail"]; !ok || email != nil {
		t.Fatalf("unexpected metadata email %v", email)
	}
}

func TestOKFSingleLine(t *testing.T) {
	// JavaScript's \s takes U+FEFF as a space but not U+0085.
	if got := singleLine(" a\u00a0\tb\ufeff c\u0085d \n"); got != "a b c\u0085d" {
		t.Fatalf("unexpected line %q", got)
	}
}
