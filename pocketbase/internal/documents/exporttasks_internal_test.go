package documents

// These tests port server/queues/tasks/ExportTask.test.ts,
// ExportMarkdownZipTask.test.ts and ExportTextBundleZipTask.test.ts, with
// the Go server's own checks (HTML, a document tree, the queue) after them.

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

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

// recorder records the events the tasks publish.
type recorder struct {
	mu     sync.Mutex
	events []events.Event
}

func (p *recorder) Publish(_ core.App, ev events.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, ev)
	return nil
}

func (p *recorder) named(name string) []events.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []events.Event
	for _, ev := range p.events {
		if ev.Name == name {
			out = append(out, ev)
		}
	}
	return out
}

type exportFixture struct {
	app       core.App
	deps      service.Deps
	published *recorder
	team      *core.Record
	user      *core.Record
	urlIDs    int
}

func newExportFixture(t *testing.T) *exportFixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	p := &recorder{}
	cfg := files.Config{SecretKey: "secret", URL: "https://outline.test", KeyPrefix: "outline"}
	f := &exportFixture{app: app, published: p}
	f.deps = service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}, Events: p, Files: &cfg}.WithDefaults(app)
	f.team = testutil.Team(t, app, "Acme")
	f.user = testutil.User(t, app, f.team, "ana@acme.test", "admin")
	return f
}

func (f *exportFixture) exporter() *exporter { return &exporter{deps: f.deps} }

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
	return testutil.Save(t, f.app, fileoperations.Collection, data)
}

// export runs loadDataAndExport for the operation and returns the
// archive's entries and their comments.
func (f *exportFixture) export(t *testing.T, op *core.Record) (map[string]string, map[string]string, error) {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "export-*.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := f.exporter().export(context.Background(), f.app, op, f.user, op.GetString("format"), file); err != nil {
		return nil, nil, err
	}
	entries, comments := unzipFile(t, file.Name())
	return entries, comments, nil
}

// exportCollection is ExportTask.exportCollections for one collection.
func (f *exportFixture) exportCollection(t *testing.T, c *core.Record, format string) map[string]string {
	t.Helper()
	entries, _, err := f.export(t, f.fileOperation(t, format, map[string]any{"outlineCollectionId": c.Id}))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func unzipFile(t *testing.T, name string) (map[string]string, map[string]string) {
	t.Helper()
	z, err := zip.OpenReader(name)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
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

func names(entries map[string]string) []string {
	out := make([]string, 0, len(entries))
	for name := range entries {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func (f *exportFixture) reload(t *testing.T, rec *core.Record) *core.Record {
	t.Helper()
	fresh, err := f.app.FindRecordById(rec.Collection().Name, rec.Id)
	if err != nil {
		t.Fatal(err)
	}
	return fresh
}

func (f *exportFixture) notifications(t *testing.T) []*core.Record {
	t.Helper()
	recs, err := f.app.FindAllRecords("notifications", dbx.HashExp{"userId": f.user.Id})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// --- ExportTask -------------------------------------------------------------

func TestExportTaskNotifiesOnCompletion(t *testing.T) {
	f := newExportFixture(t)
	op := f.fileOperation(t, "outline-markdown", nil)

	// should notify the user in the app when the export completes
	if err := f.exporter().perform(context.Background(), f.app, op.Id, "outline-markdown"); err != nil {
		t.Fatal(err)
	}
	notifications := f.notifications(t)
	if len(notifications) != 1 || notifications[0].GetString("event") != "emails.export_completed" || notifications[0].GetString("fileOperationId") != op.Id {
		t.Fatalf("unexpected notifications %v", notifications)
	}
	op = f.reload(t, op)
	if op.GetString("state") != "complete" || op.GetString("url") != files.URLForKey(op.GetString("key")) || op.GetInt("size") == 0 {
		t.Fatalf("unexpected file operation %v", op.PublicExport())
	}
	if ok, err := f.deps.Storage.Exists(op.GetString("key")); err != nil || !ok {
		t.Fatalf("the export was not stored: %v", err)
	}

	// Each state change is sent to the client, and the notification is
	// created with an event.
	var states []any
	for _, ev := range f.published.named("fileOperations.update") {
		states = append(states, ev.Data["state"])
		if ev.ModelID != op.Id || ev.ActorID != f.user.Id || ev.TeamID != f.team.Id || ev.Data["id"] != op.Id {
			t.Fatalf("unexpected event %+v", ev)
		}
	}
	if !slices.Equal(states, []any{"creating", "uploading", "complete"}) {
		t.Fatalf("unexpected states %v", states)
	}
	if evs := f.published.named("notifications.create"); len(evs) != 1 || evs[0].ModelID != notifications[0].Id || evs[0].UserID != f.user.Id {
		t.Fatalf("unexpected notification events %+v", evs)
	}
}

func TestExportTaskNotifiesOnFailure(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Docs")

	// A document that is not in its collection's structure cannot be
	// exported.
	d := f.doc(t, c, "Lost")
	op := f.fileOperation(t, "outline-markdown", map[string]any{"documentId": d.Id})

	// should notify the user in the app when the export fails
	err := f.exporter().perform(context.Background(), f.app, op.Id, "outline-markdown")
	if err == nil || err.Error() != "Document not found in collection tree" {
		t.Fatalf("unexpected error %v", err)
	}
	notifications := f.notifications(t)
	if len(notifications) != 1 || notifications[0].GetString("fileOperationId") != op.Id {
		t.Fatalf("unexpected notifications %v", notifications)
	}
	op = f.reload(t, op)
	if op.GetString("state") != "error" || op.GetString("error") != "Document not found in collection tree" {
		t.Fatalf("unexpected file operation %v", op.PublicExport())
	}
}

func TestExportTaskNotificationSource(t *testing.T) {
	f := newExportFixture(t)
	c := f.collection(t, "Private")
	c.Set("permission", "")
	if err := f.app.Save(c); err != nil {
		t.Fatal(err)
	}
	op := f.fileOperation(t, "outline-markdown", map[string]any{"outlineCollectionId": c.Id})

	// The notification keeps its source, so that it can be revoked when the
	// user can no longer read it (RevokeUserNotificationsTask is not
	// ported yet).
	if err := f.exporter().perform(context.Background(), f.app, op.Id, "outline-markdown"); err != nil {
		t.Fatal(err)
	}
	notifications := f.notifications(t)
	if len(notifications) != 1 || notifications[0].GetString("outlineCollectionId") != c.Id {
		t.Fatalf("unexpected notifications %v", notifications)
	}
}

func TestExportTaskUnsubscribed(t *testing.T) {
	f := newExportFixture(t)
	f.user.Set("notificationSettings", map[string]any{"emails.export_completed": false})
	if err := f.app.Save(f.user); err != nil {
		t.Fatal(err)
	}
	op := f.fileOperation(t, "outline-markdown", nil)

	// should not notify a user that is not subscribed
	if err := f.exporter().perform(context.Background(), f.app, op.Id, "outline-markdown"); err != nil {
		t.Fatal(err)
	}
	if n := f.notifications(t); len(n) != 0 {
		t.Fatalf("unexpected notifications %v", n)
	}
}

func TestExportTaskTruncatesErrors(t *testing.T) {
	// lodash's truncate with a length of 255.
	long := strings.Repeat("a", 300)
	if got := truncateWithEllipsis(long, 255); got != strings.Repeat("a", 252)+"..." {
		t.Fatalf("unexpected %q", got)
	}
	if got := truncateWithEllipsis("short", 255); got != "short" {
		t.Fatalf("unexpected %q", got)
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
	if got := names(entries); !slices.Equal(got, []string{"Docs/Test1.md", "Docs/Test2.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}

	// Documents with the same title get their own paths.
	same := f.doc(t, c, "Test1")
	f.structure(t, c, node(one), node(two), node(same))
	if got := names(f.exportCollection(t, c, "outline-markdown")); !slices.Equal(got, []string{"Docs/Test1 (1).md", "Docs/Test1.md", "Docs/Test2.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}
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
		t.Fatalf("unexpected attachment entry %q in %v", got, names(entries))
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
	_, _, err := f.export(t, f.fileOperation(t, "outline-markdown", map[string]any{"outlineCollectionId": c.Id}))
	if err == nil || !strings.Contains(err.Error(), "too many levels of symbolic links") {
		t.Fatalf("unexpected error %v", err)
	}

	// should fail the export when an attachment read is interrupted: here,
	// when the job is cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	op := f.fileOperation(t, "outline-markdown", map[string]any{"outlineCollectionId": c.Id})
	if err := f.exporter().export(ctx, f.app, op, f.user, "outline-markdown", io.Discard); !errors.Is(err, context.Canceled) {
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
		t.Fatalf("unexpected attachment entry %q in %v", got, names(entries))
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
	if got := names(entries); !slices.Equal(got, want) {
		t.Fatalf("unexpected entries %v", got)
	}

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
		t.Fatalf("unexpected asset %q in %v", got, names(entries))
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
		t.Fatalf("the image is not beside the page: %v", names(entries))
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
	if got := names(entries); !slices.Equal(got, []string{"Root Page.md", "Root Page/Child.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}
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
	private.Set("permission", "")
	archived := f.collection(t, "Archived")
	archived.Set("archivedAt", types.NowDateTime())
	personal := f.collection(t, "Mine")
	personal.Set("ownerId", f.user.Id)
	for _, c := range []*core.Record{private, archived, personal} {
		if err := f.app.Save(c); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []*core.Record{open, private, archived, personal} {
		f.structure(t, c, node(f.doc(t, c, "Page")))
	}

	// A workspace export leaves out archived and personal collections, and
	// private ones unless asked, and collections with the same name get
	// their own directories.
	run := func(options map[string]any) []string {
		entries, _, err := f.export(t, f.fileOperation(t, "outline-markdown", map[string]any{"options": options}))
		if err != nil {
			t.Fatal(err)
		}
		return names(entries)
	}
	if got := run(map[string]any{"includePrivate": false}); !slices.Equal(got, []string{"Docs/Page.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}
	if got := run(map[string]any{"includePrivate": true}); !slices.Equal(got, []string{"Docs (1)/Page.md", "Docs/Page.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}

	// Its owner can export a personal collection.
	entries := f.exportCollection(t, personal, "outline-markdown")
	if got := names(entries); !slices.Equal(got, []string{"Mine/Page.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}

	// The attachments of a workspace export must fit in MAXIMUM_EXPORT_SIZE.
	f.attachment(t, "big.png", make([]byte, 2048))
	e := &exporter{deps: f.deps, maxSize: 1024}
	file, err := os.CreateTemp(t.TempDir(), "export-*.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	op := f.fileOperation(t, "outline-markdown", map[string]any{"options": map[string]any{"includeAttachments": true}})
	err = e.export(context.Background(), f.app, op, f.user, "outline-markdown", file)
	if err == nil || err.Error() != "2 KB of attachments in workspace is larger than maximum export size of 1 KB." {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestExportRunsFromFileOperationsCreate(t *testing.T) {
	f := newExportFixture(t)
	q := jobs.New(f.app, jobs.Config{PollInterval: 10 * time.Millisecond})
	t.Cleanup(q.Stop)
	f.deps.Jobs, f.deps.Events = q, q
	events.Register(f.app, q, fileoperations.Collection)
	RegisterTasks(q, f.deps)
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	c := f.collection(t, "Docs")
	f.structure(t, c, node(f.doc(t, c, "Page")))

	// An audited export is created with fileOperations.create, which
	// FileOperationCreatedProcessor turns into the format's task.
	ops, err := f.app.FindCachedCollectionByNameOrId(fileoperations.Collection)
	if err != nil {
		t.Fatal(err)
	}
	op := core.NewRecord(ops)
	op.Load(map[string]any{
		"type": "export", "state": "creating", "format": "textbundle", "key": "uploads/" + f.team.Id + "/docs.zip",
		"userId": f.user.Id, "teamId": f.team.Id, "outlineCollectionId": c.Id,
	})
	if err := f.app.SaveWithContext(reqctx.WithEvent(context.Background(), reqctx.EventOptions{}), op); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.reload(t, op).GetString("state") != "complete" {
		if time.Now().After(deadline) {
			t.Fatalf("the export did not complete: %v", f.reload(t, op).PublicExport())
		}
		time.Sleep(10 * time.Millisecond)
	}
	data, err := f.deps.Storage.Read(op.GetString("key"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "export.zip")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	entries, _ := unzipFile(t, path)
	if got := names(entries); !slices.Equal(got, []string{"Docs/Page.textbundle/info.json", "Docs/Page.textbundle/text.markdown"}) {
		t.Fatalf("unexpected entries %v", got)
	}
}
