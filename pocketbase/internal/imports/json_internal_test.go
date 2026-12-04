package imports

// Mirrors server/queues/tasks/JSONAPIImportTask.test.ts: a JSON export zip
// is imported end to end, task by task, then saved by the processor.

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// The source user that every generated export names as the author.
const (
	fixtureUserID    = "ccec260a-e060-4925-ade8-17cfabaf2cac"
	fixtureUserEmail = "hmac.devo@gmail.com"
)

// jsonZip is a generated JSON export.
type jsonZip struct {
	data                        []byte
	collectionURLID             string
	documentOneURLID, docTwoURL string
}

// buildJSONExportZip is buildJSONExportZip: a collection with two
// documents, the first linking the second, the collection and an image.
// Each call has new ids and urlIds.
func buildJSONExportZip(t *testing.T) *jsonZip {
	t.Helper()
	collectionID, documentOneID, documentTwoID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	z := &jsonZip{collectionURLID: urls.NewURLID(), documentOneURLID: urls.NewURLID(), docTwoURL: urls.NewURLID()}
	attachmentID := uuid.NewString()
	attachmentKey := fmt.Sprintf("uploads/%s/%s/pikachu.jpg", fixtureUserID, attachmentID)
	link := func(text, href string) map[string]any {
		return map[string]any{"type": "paragraph", "content": []any{map[string]any{
			"type": "text", "text": text,
			"marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": href, "title": nil}}},
		}}}
	}
	paragraph := func(text string) map[string]any {
		return map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}}
	}
	document := func(id, urlID, title string, content ...any) map[string]any {
		return map[string]any{
			"id": id, "urlId": urlID, "title": title, "icon": nil, "color": nil,
			"data":        map[string]any{"type": "doc", "content": content},
			"createdById": fixtureUserID, "createdByName": "hmac.devo", "createdByEmail": fixtureUserEmail,
			"createdAt": "2024-07-18T18:03:41.622Z", "updatedAt": "2024-07-18T18:04:46.133Z",
			"publishedAt": "2024-07-18T18:03:45.710Z", "fullWidth": false, "parentDocumentId": nil,
		}
	}
	export := map[string]any{
		"collection": map[string]any{
			"id": collectionID, "urlId": z.collectionURLID, "name": "Test JSON",
			"data": map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph"}}},
			"sort": map[string]any{"field": "index", "direction": "asc"}, "icon": "beaker", "color": "#FF825C",
			"permission": nil,
			"documentStructure": []any{
				map[string]any{"id": documentOneID, "title": "Document 1", "children": []any{}},
				map[string]any{"id": documentTwoID, "title": "Document 2", "children": []any{}},
			},
		},
		"documents": map[string]any{
			documentOneID: document(documentOneID, z.documentOneURLID, "Document 1",
				paragraph("Some random text"),
				link("see doc two", "/doc/document-2-"+z.docTwoURL),
				link("see collection", "/collection/test-json-"+z.collectionURLID),
				map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "image", "attrs": map[string]any{
					"src": "/api/attachments.redirect?id=" + attachmentID, "alt": nil, "layoutClass": nil, "title": nil,
				}}}},
			),
			documentTwoID: document(documentTwoID, z.docTwoURL, "Document 2", paragraph("Doc two body")),
		},
		"attachments": map[string]any{
			attachmentID: map[string]any{
				"id": attachmentID, "documentId": documentOneID, "contentType": "image/jpeg",
				"name": "pikachu.jpg", "size": 6, "key": attachmentKey,
			},
		},
	}
	metadata := map[string]any{
		"exportVersion": 1, "version": "0.78.0-0", "createdAt": "2024-07-18T18:18:14.221Z",
		"createdById": fixtureUserID, "createdByEmail": fixtureUserEmail,
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, data := range map[string][]byte{"metadata.json": mustJSON(metadata), "Test JSON.json": mustJSON(export), attachmentKey: []byte("pixels")} {
		fw, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	z.data = buf.Bytes()
	return z
}

type importOptions struct {
	userID, storageKey       string
	collectionID, documentID string
}

// runImport is runImport: the bootstrap task, every task it leads to, the
// bootstrap again to complete the import, then the processor's save. It
// returns the import.
func (f *taskFixture) runImport(t *testing.T, z *jsonZip, opts importOptions) *core.Record {
	t.Helper()
	return f.runArchive(t, jsonImporter, z.data, opts)
}

// runArchive is runImport with the importer of an archive.
func (f *taskFixture) runArchive(t *testing.T, im *Importer, data []byte, opts importOptions) *core.Record {
	t.Helper()
	ctx := context.Background()
	key := cmp.Or(opts.storageKey, "uploads/"+uuid.NewString()+"/export.zip")
	if err := f.deps.Storage.Store(key, data); err != nil {
		t.Fatal(err)
	}
	root := map[string]any{"externalId": uuid.NewString()}
	if opts.collectionID == "" && opts.documentID == "" {
		root["permission"] = policy.PermissionRead
	}
	user := cmp.Or(opts.userID, f.admin.Id)
	teamID, err := f.teamOf(user)
	if err != nil {
		t.Fatal(err)
	}
	imp := testutil.Save(t, f.app, Collection, map[string]any{
		"name": "export.zip", "service": im.Service, "state": policy.ImportInProgress, "input": []any{root},
		"scratch": map[string]any{"storageKey": key}, "createdById": user, "teamId": teamID,
		"outlineCollectionId": opts.collectionID, "documentId": opts.documentID,
	})
	bootstrap := testutil.Save(t, f.app, TasksCollection, map[string]any{
		"state": taskCreated, "phase": phaseBootstrap, "importId": imp.Id, "input": []any{map[string]any{"externalId": root["externalId"]}},
	})
	r := &runner{im: im, deps: f.deps, files: files.NewImports(f.app, f.deps.Files, f.deps.Storage)}
	if err := r.perform(ctx, f.app, bootstrap.Id); err != nil {
		t.Fatal(err)
	}
	for {
		next, err := nextTask(f.app, imp.Id)
		if err != nil {
			t.Fatal(err)
		}
		if next == nil {
			break
		}
		if err := r.perform(ctx, f.app, next.Id); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.perform(ctx, f.app, bootstrap.Id); err != nil {
		t.Fatal(err)
	}
	if err := r.process(ctx, f.app, events.Event{Name: "imports.processed", ModelID: imp.Id, TeamID: teamID, ActorID: user}); err != nil {
		t.Fatal(err)
	}
	return f.reload(t, imp)
}

func (f *taskFixture) teamOf(userID string) (string, error) {
	u, err := f.app.FindRecordById("users", userID)
	if err != nil {
		return "", err
	}
	return u.GetString("teamId"), nil
}

// deleteImport runs the processor of the import's service on
// imports.delete, as the admin.
func (f *taskFixture) deleteImport(t *testing.T, imp *core.Record) {
	t.Helper()
	i := slices.IndexFunc(importers, func(im *Importer) bool { return im.Service == imp.GetString("service") })
	r := &runner{im: importers[i], deps: f.deps}
	ev := events.Event{Name: "imports.delete", ModelID: imp.Id, TeamID: imp.GetString("teamId"), ActorID: f.admin.Id, IP: "127.0.0.1"}
	if err := r.process(context.Background(), f.app, ev); err != nil {
		t.Fatal(err)
	}
}

func (f *taskFixture) find(t *testing.T, collection string, where dbx.HashExp) []*core.Record {
	t.Helper()
	var recs []*core.Record
	if err := f.app.RecordQuery(collection).Where(where).OrderBy("title ASC").All(&recs); err != nil {
		// collections have no title.
		recs = nil
		if err := f.app.RecordQuery(collection).Where(where).All(&recs); err != nil {
			t.Fatal(err)
		}
	}
	return recs
}

// imported returns the live documents of the import, by title.
func (f *taskFixture) imported(t *testing.T, imp *core.Record) map[string]*core.Record {
	t.Helper()
	out := map[string]*core.Record{}
	for _, d := range f.find(t, "documents", dbx.HashExp{"apiImportId": imp.Id, "deletedAt": ""}) {
		out[d.GetString("title")] = d
	}
	return out
}

// linkHref is the href of the link in the document's paragraph at index.
func linkHref(t *testing.T, d *core.Record, index int) string {
	t.Helper()
	var doc struct {
		Content []struct {
			Content []struct {
				Marks []struct {
					Type  string         `json:"type"`
					Attrs map[string]any `json:"attrs"`
				} `json:"marks"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := d.UnmarshalJSONField("content", &doc); err != nil {
		t.Fatal(err)
	}
	for _, m := range doc.Content[index].Content[0].Marks {
		if m.Type == "link" {
			href, _ := m.Attrs["href"].(string)
			return href
		}
	}
	return ""
}

func TestJSONImportsCollectionsDocumentsAndAttachments(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.runImport(t, buildJSONExportZip(t), importOptions{})
	if imp.GetString("state") != policy.ImportCompleted || imp.GetInt("documentCount") != 3 {
		t.Fatalf("import = %q, %d documents", imp.GetString("state"), imp.GetInt("documentCount"))
	}
	cols := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id})
	if len(cols) != 1 || cols[0].GetString("name") != "Test JSON" || cols[0].GetString("permission") != policy.PermissionRead {
		t.Fatalf("collections = %v", cols)
	}
	docs := f.imported(t, imp)
	if len(docs) != 2 {
		t.Fatalf("documents = %v", docs)
	}
	if n := testutil.Count(t, f.app, "attachments", dbx.HashExp{"teamId": f.team.Id}); n < 1 {
		t.Fatalf("attachments = %d", n)
	}

	// The collection lists its documents, first created last, and its
	// creator manages it.
	var structure []map[string]any
	if err := cols[0].UnmarshalJSONField("documentStructure", &structure); err != nil {
		t.Fatal(err)
	}
	if len(structure) != 2 {
		t.Fatalf("structure = %v", structure)
	}
	for _, d := range docs {
		if d.GetString("publishedAt") == "" || d.GetString("outlineCollectionId") != cols[0].Id {
			t.Fatalf("document %q: publishedAt %q, collection %q", d.GetString("title"), d.GetString("publishedAt"), d.GetString("outlineCollectionId"))
		}
	}
	if n := testutil.Count(t, f.app, "user_permissions", dbx.HashExp{"outlineCollectionId": cols[0].Id, "userId": f.admin.Id, "permission": policy.PermissionAdmin}); n != 1 {
		t.Fatalf("manager memberships = %d", n)
	}
	if !f.events.Has("collections.create") || !f.events.Has("documents.create") {
		t.Fatal("expected collections.create and documents.create events")
	}
}

// JSON files below the top of the zip, such as attachments, are not
// collections: like Outline, the import only needs them to be valid JSON.
func TestJSONImportsAnArchiveWithJSONAttachments(t *testing.T) {
	f := newTaskFixture(t)
	collection := fmt.Sprintf(`{"collection":{"id":%q,"name":"Data"},"documents":{},"attachments":{}}`, uuid.NewString())
	data, err := os.ReadFile(writeZip(t, [2]string{"Data.json", collection}, [2]string{"uploads/u/a/data.json", `[1, 2, 3]`}))
	if err != nil {
		t.Fatal(err)
	}
	imp := f.runImport(t, &jsonZip{data: data}, importOptions{})
	if imp.GetString("state") != policy.ImportCompleted {
		t.Fatalf("state = %q (%q)", imp.GetString("state"), imp.GetString("error"))
	}
	if cols := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id}); len(cols) != 1 || cols[0].GetString("name") != "Data" {
		t.Fatalf("collections = %v", cols)
	}
}

// imports.processed that runs again once the import completed saves its
// collections and documents once.
func TestJSONSavesAnImportOnce(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.runImport(t, buildJSONExportZip(t), importOptions{})
	ev := events.Event{Name: "imports.processed", ModelID: imp.Id, TeamID: f.team.Id, ActorID: f.admin.Id}
	if err := (&runner{im: jsonImporter, deps: f.deps}).process(context.Background(), f.app, ev); err != nil {
		t.Fatal(err)
	}
	if n := testutil.Count(t, f.app, "collections", dbx.HashExp{"apiImportId": imp.Id}); n != 1 {
		t.Fatalf("collections = %d", n)
	}
	if n := testutil.Count(t, f.app, "documents", dbx.HashExp{"apiImportId": imp.Id}); n != 2 {
		t.Fatalf("documents = %d", n)
	}
}

func TestJSONRewritesAttachmentReferencesWithoutStoringTheMapOnTasks(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.runImport(t, buildJSONExportZip(t), importOptions{})
	attachments := f.find(t, "attachments", dbx.HashExp{"teamId": f.team.Id})
	var contents []string
	for _, d := range f.imported(t, imp) {
		contents = append(contents, d.GetString("content"))
	}
	joined := strings.Join(contents, "")
	if !slices.ContainsFunc(attachments, func(a *core.Record) bool { return strings.Contains(joined, files.RedirectURL(a.Id)) }) {
		t.Fatalf("no document links an attachment: %s", joined)
	}
	for _, task := range f.find(t, TasksCollection, dbx.HashExp{"importId": imp.Id}) {
		if strings.Contains(task.GetString("input"), "attachmentIdMap") {
			t.Fatalf("task input has the attachment map: %s", task.GetString("input"))
		}
	}
}

func TestJSONDeletesTheSourceArchiveAfterTheImportCompletes(t *testing.T) {
	f := newTaskFixture(t)
	key := "uploads/" + f.admin.Id + "/" + uuid.NewString() + "/import.zip"
	source := testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": f.team.Id, "userId": f.admin.Id, "key": key, "contentType": "application/zip", "size": 10, "acl": "private",
	})
	imp := f.runImport(t, buildJSONExportZip(t), importOptions{storageKey: key})
	if raw := imp.GetString("scratch"); raw != "" && raw != "null" {
		t.Fatalf("scratch = %s", raw)
	}
	if _, err := f.app.FindRecordById("attachments", source.Id); err == nil {
		t.Fatal("the source attachment was not deleted")
	}
}

func TestJSONCompletesTheImportWhenSourceArchiveCleanupFails(t *testing.T) {
	f := newTaskFixture(t)
	key := "uploads/" + f.admin.Id + "/" + uuid.NewString() + "/import.zip"
	source := testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": f.team.Id, "userId": f.admin.Id, "key": key, "contentType": "application/zip", "size": 10, "acl": "private",
	})
	f.app.OnRecordDelete("attachments").BindFunc(func(e *core.RecordEvent) error {
		return errors.New("Storage unavailable")
	})
	imp := f.runImport(t, buildJSONExportZip(t), importOptions{storageKey: key})
	if imp.GetString("state") != policy.ImportCompleted {
		t.Fatalf("state = %q", imp.GetString("state"))
	}
	if _, err := f.app.FindRecordById("attachments", source.Id); err != nil {
		t.Fatal("the source attachment was deleted")
	}
}

func TestJSONRewritesInternalDocumentLinksToTheNewURLIDs(t *testing.T) {
	f := newTaskFixture(t)
	z := buildJSONExportZip(t)

	// A document with the exported urlId makes the import choose another.
	testutil.Document(t, f.app, nil, f.admin, "Existing", map[string]any{"urlId": z.docTwoURL})
	imp := f.runImport(t, z, importOptions{})
	docs := f.imported(t, imp)
	one, two := docs["Document 1"], docs["Document 2"]
	if one == nil || two == nil {
		t.Fatalf("documents = %v", docs)
	}
	if two.GetString("urlId") == z.docTwoURL {
		t.Fatal("Document 2 kept a urlId that was taken")
	}
	if href := linkHref(t, one, 1); href != "/doc/document-2-"+two.GetString("urlId") {
		t.Fatalf("href = %q", href)
	}
}

func TestJSONRewritesInternalCollectionLinksToSluggedCollectionPaths(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.runImport(t, buildJSONExportZip(t), importOptions{})
	c := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id})[0]
	one := f.imported(t, imp)["Document 1"]
	if href := linkHref(t, one, 2); href != urls.CollectionPath(c.GetString("name"), c.GetString("urlId")) {
		t.Fatalf("href = %q", href)
	}
}

func TestJSONUserMapping(t *testing.T) {
	authors := func(t *testing.T, f *taskFixture, imp *core.Record) map[string]string {
		out := map[string]string{}
		for title, d := range f.imported(t, imp) {
			if d.GetString("createdById") != d.GetString("lastModifiedById") {
				t.Fatalf("%s: createdById %q, lastModifiedById %q", title, d.GetString("createdById"), d.GetString("lastModifiedById"))
			}
			out[title] = d.GetString("createdById")
		}
		if len(out) != 2 {
			t.Fatalf("documents = %v", out)
		}
		return out
	}
	expectAll := func(t *testing.T, got map[string]string, want string) {
		t.Helper()
		for title, id := range got {
			if id != want {
				t.Fatalf("%s: author %q, want %q", title, id, want)
			}
		}
	}

	t.Run("maps createdById to an existing user by id", func(t *testing.T) {
		f := newTaskFixture(t)
		original := testutil.Save(t, f.app, "users", map[string]any{"id": fixtureUserID, "name": "Original", "email": "original@acme.test", "teamId": f.team.Id, "role": "member"})
		expectAll(t, authors(t, f, f.runImport(t, buildJSONExportZip(t), importOptions{})), original.Id)
	})
	t.Run("falls back to email matching when the id does not match", func(t *testing.T) {
		f := newTaskFixture(t)
		original := testutil.User(t, f.app, f.team, fixtureUserEmail, "member")
		expectAll(t, authors(t, f, f.runImport(t, buildJSONExportZip(t), importOptions{})), original.Id)
	})
	t.Run("matches an email stored with capitals", func(t *testing.T) {
		f := newTaskFixture(t)
		original := testutil.User(t, f.app, f.team, "Hmac.Devo@Gmail.com", "member")
		expectAll(t, authors(t, f, f.runImport(t, buildJSONExportZip(t), importOptions{})), original.Id)
	})
	t.Run("falls back to the importing user when no user matches", func(t *testing.T) {
		f := newTaskFixture(t)
		expectAll(t, authors(t, f, f.runImport(t, buildJSONExportZip(t), importOptions{})), f.admin.Id)
	})
	t.Run("does not match users of another team", func(t *testing.T) {
		f := newTaskFixture(t)
		testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), fixtureUserEmail, "member")
		expectAll(t, authors(t, f, f.runImport(t, buildJSONExportZip(t), importOptions{})), f.admin.Id)
	})
}

func TestJSONImportIntoAnExistingCollection(t *testing.T) {
	t.Run("materializes root nodes as root documents without creating collections", func(t *testing.T) {
		f := newTaskFixture(t)
		dest := testutil.Collection(t, f.app, f.admin, "Destination", policy.PermissionReadWrite)
		imp := f.runImport(t, buildJSONExportZip(t), importOptions{collectionID: dest.Id})
		if cols := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id}); len(cols) != 0 {
			t.Fatalf("collections = %v", cols)
		}
		docs := f.imported(t, imp)
		if len(docs) != 3 {
			t.Fatalf("documents = %v", docs)
		}
		root := docs["Test JSON"]
		for title, d := range docs {
			if d.GetString("outlineCollectionId") != dest.Id {
				t.Fatalf("%s is in collection %q", title, d.GetString("outlineCollectionId"))
			}
		}
		if root.GetString("parentDocumentId") != "" || docs["Document 1"].GetString("parentDocumentId") != root.Id || docs["Document 2"].GetString("parentDocumentId") != root.Id {
			t.Fatal("the documents are not nested under the root document")
		}
		dest = f.reload(t, dest)
		if !strings.Contains(dest.GetString("documentStructure"), root.Id) {
			t.Fatalf("structure = %s", dest.GetString("documentStructure"))
		}
		if !f.events.Has("collections.update") {
			t.Fatal("collections.update was not published")
		}
	})
	t.Run("rewrites collection links to the materialized document path", func(t *testing.T) {
		f := newTaskFixture(t)
		dest := testutil.Collection(t, f.app, f.admin, "Destination", policy.PermissionReadWrite)
		imp := f.runImport(t, buildJSONExportZip(t), importOptions{collectionID: dest.Id})
		docs := f.imported(t, imp)
		root := docs["Test JSON"]
		href := linkHref(t, docs["Document 1"], 2)
		if href != urls.DocumentPath(root.GetString("title"), root.GetString("urlId")) {
			t.Fatalf("href = %q", href)
		}
	})
}

func TestJSONImportIntoAnExistingDocument(t *testing.T) {
	t.Run("nests the imported subtree under the destination document", func(t *testing.T) {
		f := newTaskFixture(t)
		dest := testutil.Collection(t, f.app, f.admin, "Destination", policy.PermissionReadWrite)
		destDoc := testutil.Document(t, f.app, dest, f.admin, "Parent", nil)
		imp := f.runImport(t, buildJSONExportZip(t), importOptions{documentID: destDoc.Id})
		if cols := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id}); len(cols) != 0 {
			t.Fatalf("collections = %v", cols)
		}
		docs := f.imported(t, imp)
		if len(docs) != 3 || docs["Test JSON"].GetString("parentDocumentId") != destDoc.Id {
			t.Fatalf("documents = %v", docs)
		}
		for title, d := range docs {
			if d.GetString("outlineCollectionId") != dest.Id {
				t.Fatalf("%s is in collection %q", title, d.GetString("outlineCollectionId"))
			}
		}
	})
	t.Run("copies parent document memberships to every imported document", func(t *testing.T) {
		f := newTaskFixture(t)
		member := testutil.User(t, f.app, f.team, "member@acme.test", "member")
		dest := testutil.Collection(t, f.app, f.admin, "Destination", "")
		destDoc := testutil.Document(t, f.app, dest, f.admin, "Parent", nil)
		source := testutil.Save(t, f.app, "user_permissions", map[string]any{
			"documentId": destDoc.Id, "userId": member.Id, "permission": policy.PermissionRead, "createdById": f.admin.Id,
		})
		imp := f.runImport(t, buildJSONExportZip(t), importOptions{documentID: destDoc.Id})
		docs := f.imported(t, imp)
		if len(docs) != 3 {
			t.Fatalf("documents = %v", docs)
		}
		for title, d := range docs {
			ms := f.find(t, "user_permissions", dbx.HashExp{"documentId": d.Id, "userId": member.Id})
			if len(ms) != 1 || ms[0].GetString("sourceId") != source.Id {
				t.Fatalf("%s: memberships = %v", title, ms)
			}
		}
	})
}

func TestJSONDeletingAnImportIntoAnExistingCollection(t *testing.T) {
	t.Run("removes only the created documents, leaving the destination intact", func(t *testing.T) {
		f := newTaskFixture(t)
		dest := testutil.Collection(t, f.app, f.admin, "Destination", policy.PermissionReadWrite)
		existing := testutil.Document(t, f.app, dest, f.admin, "Existing", nil)
		imp := f.runImport(t, buildJSONExportZip(t), importOptions{collectionID: dest.Id})
		if docs := f.imported(t, imp); len(docs) != 3 {
			t.Fatalf("documents = %v", docs)
		}
		f.deleteImport(t, imp)
		if docs := f.imported(t, imp); len(docs) != 0 {
			t.Fatalf("documents left = %v", docs)
		}
		if f.reload(t, dest).GetString("deletedAt") != "" || f.reload(t, existing).GetString("deletedAt") != "" {
			t.Fatal("the destination was deleted")
		}
	})
	t.Run("keeps documents added below imported content", func(t *testing.T) {
		f := newTaskFixture(t)
		dest := testutil.Collection(t, f.app, f.admin, "Destination", policy.PermissionReadWrite)
		imp := f.runImport(t, buildJSONExportZip(t), importOptions{collectionID: dest.Id})
		root := f.imported(t, imp)["Test JSON"]
		child := testutil.Document(t, f.app, dest, f.admin, "Child", map[string]any{"parentDocumentId": root.Id})
		f.deleteImport(t, imp)
		child = f.reload(t, child)
		if child.GetString("deletedAt") != "" || child.GetString("parentDocumentId") != "" {
			t.Fatalf("child: deletedAt %q, parent %q", child.GetString("deletedAt"), child.GetString("parentDocumentId"))
		}
		if !strings.Contains(f.reload(t, dest).GetString("documentStructure"), child.Id) {
			t.Fatal("the child is not in the destination's structure")
		}
	})
}

// Beyond the Node tests: deleting an import that created a collection
// deletes it with its documents.
func TestJSONDeletingAnImportDeletesItsCollections(t *testing.T) {
	f := newTaskFixture(t)

	// A team keeps one collection.
	testutil.Collection(t, f.app, f.admin, "Kept", policy.PermissionReadWrite)
	imp := f.runImport(t, buildJSONExportZip(t), importOptions{})
	f.deleteImport(t, imp)
	if cols := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id, "deletedAt": ""}); len(cols) != 0 {
		t.Fatalf("collections left = %v", cols)
	}
	if docs := f.imported(t, imp); len(docs) != 0 {
		t.Fatalf("documents left = %v", docs)
	}
}

func TestRewriteAttachmentReferences(t *testing.T) {
	rewrite := func(t *testing.T, node map[string]any, ids map[string]string) map[string]any {
		t.Helper()
		out, err := rewriteAttachmentReferences(mustJSON(map[string]any{"type": "doc", "content": []any{node}}), ids)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct{ Content []map[string]any }
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Content[0]
	}
	imageAttrs := func(n map[string]any) map[string]any {
		return n["content"].([]any)[0].(map[string]any)["attrs"].(map[string]any)
	}
	image := func(src string) map[string]any {
		return map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "image", "attrs": map[string]any{"src": src, "alt": nil}}}}
	}

	t.Run("rewrites image src to the new attachment id", func(t *testing.T) {
		got := imageAttrs(rewrite(t, image("/api/attachments.redirect?id=external-1"), map[string]string{"external-1": "new-1"}))
		if got["src"] != "/api/attachments.redirect?id=new-1" {
			t.Fatalf("src = %v", got["src"])
		}
	})
	t.Run("rewrites attachment node href and id together", func(t *testing.T) {
		got := rewrite(t, map[string]any{"type": "attachment", "attrs": map[string]any{
			"id": "external-2", "href": "/api/attachments.redirect?id=external-2", "title": "a.pdf",
		}}, map[string]string{"external-2": "new-2"})["attrs"].(map[string]any)
		if got["href"] != "/api/attachments.redirect?id=new-2" || got["id"] != "new-2" {
			t.Fatalf("attrs = %v", got)
		}
	})
	t.Run("leaves unknown references untouched", func(t *testing.T) {
		got := imageAttrs(rewrite(t, image("/api/attachments.redirect?id=does-not-exist"), map[string]string{"external-1": "new-1"}))
		if got["src"] != "/api/attachments.redirect?id=does-not-exist" {
			t.Fatalf("src = %v", got["src"])
		}
	})
}
