package mcp_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests port server/mcp/tools/documents.test.ts.

// draft creates a draft without a collection as user.
func (f *fixture) draft(t *testing.T, user *core.Record) *core.Record {
	t.Helper()
	return f.create(t, user, map[string]any{"title": "Draft " + nextName()})
}

// child creates a published document under parent as user.
func (f *fixture) child(t *testing.T, user, parent *core.Record) *core.Record {
	t.Helper()
	return f.create(t, user, map[string]any{"parentDocumentId": parent.Id, "title": "Child " + nextName(), "publish": true})
}

// apiOK calls an API method as user, expecting it to succeed.
func (f *fixture) apiOK(t *testing.T, user *core.Record, method string, body map[string]any) {
	t.Helper()
	f.as(t, user).Post("/api/"+method, body).Expect(t, http.StatusOK)
}

// documentIDs are the ids of the documents list_documents listed.
func documentIDs(items []map[string]any) []string {
	out := make([]string, len(items))
	for i, item := range items {
		doc, _ := item["document"].(map[string]any)
		out[i], _ = doc["id"].(string)
	}
	return out
}

func (f *fixture) listDocuments(t *testing.T, token string, args map[string]any) []map[string]any {
	t.Helper()
	res := f.callTool(t, token, "list_documents", args)
	if res.isError() {
		t.Fatalf("list_documents %v: %v", args, res.texts())
	}
	return res.list(t)
}

// --- list_documents ---------------------------------------------------------

func TestListDocuments(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{"name": "Engineering"})
	doc := f.document(t, f.user, c, "Text")
	child := f.child(t, f.user, doc)
	template := f.template(t, f.user, c, "Template body")

	list := f.listDocuments(t, token, nil)
	got := documentIDs(list)
	if !slices.Contains(got, doc.Id) || slices.Contains(got, template["id"].(string)) {
		t.Fatalf("recent documents %v", got)
	}
	for _, item := range list {
		d := item["document"].(map[string]any)
		if !absolute(d["url"]) {
			t.Fatalf("url %v", d["url"])
		}
		for _, key := range []string{"commentCount", "text", "data"} {
			if _, ok := d[key]; ok {
				t.Fatalf("%s in %v", key, d)
			}
		}
		if _, ok := item["context"]; ok {
			t.Fatalf("context without a query: %v", item)
		}
		want := map[string]string{doc.Id: "Engineering", child.Id: "Engineering › " + doc.GetString("title")}[d["id"].(string)]
		if want != "" && item["breadcrumb"] != want {
			t.Fatalf("breadcrumb of %v = %v, want %q", d["id"], item["breadcrumb"], want)
		}
	}

	// Filtering by collection, by id or urlId, adds each document's index
	// among its siblings.
	other := f.collection(t, f.user, map[string]any{})
	f.document(t, f.user, other, "Other")
	for _, id := range []string{c.Id, c.GetString("urlId")} {
		list := f.listDocuments(t, token, map[string]any{"collectionId": id})
		if got := documentIDs(list); len(got) != 2 || !slices.Contains(got, doc.Id) || !slices.Contains(got, child.Id) {
			t.Fatalf("collection %s listed %v", id, got)
		}
		for _, item := range list {
			if item["index"] != float64(0) {
				t.Fatalf("index %v", item)
			}
		}
	}

	// A query naming a document puts it first, within the filters.
	got = documentIDs(f.listDocuments(t, token, map[string]any{"query": child.Id, "collectionId": c.GetString("urlId")}))
	if len(got) == 0 || got[0] != child.Id {
		t.Fatalf("exact match listed %v", got)
	}
	if got := documentIDs(f.listDocuments(t, token, map[string]any{"query": child.Id, "collectionId": other.Id})); slices.Contains(got, child.Id) {
		t.Fatalf("exact match outside the collection: %v", got)
	}
}

func TestListDocumentsExactMatchOwners(t *testing.T) {
	f := setup(t)
	admin := testutil.User(t, f.app, f.team, "boss@acme.test", "admin")
	owner := testutil.User(t, f.app, f.team, "owner@acme.test", "member")
	c := f.collection(t, admin, map[string]any{"ownerIds": []string{owner.Id}})
	doc := f.document(t, admin, c, "Text")

	got := documentIDs(f.listDocuments(t, f.token(t, admin), map[string]any{"query": doc.Id, "ownerId": owner.Id}))
	if len(got) == 0 || got[0] != doc.Id {
		t.Fatalf("listed %v", got)
	}
}

func TestListDocumentsShared(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	author := testutil.User(t, f.app, f.team, "author@acme.test", "member")

	// Documents in a private collection the user is not a member of, shared
	// directly or through a group.
	private := f.collection(t, author, map[string]any{"permission": nil})
	direct := f.document(t, author, private, "Metaphysics")
	f.apiOK(t, author, "documents.add_user", map[string]any{"id": direct.Id, "userId": f.user.Id, "permission": "read"})
	viaGroup := f.document(t, author, private, "Metaphysics")
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Readers", "teamId": f.team.Id, "createdById": author.Id})
	testutil.Save(t, f.app, "group_users", map[string]any{"groupId": group.Id, "userId": f.user.Id, "createdById": author.Id})
	f.apiOK(t, author, "documents.add_group", map[string]any{"id": viaGroup.Id, "groupId": group.Id, "permission": "read"})
	hidden := f.document(t, author, private, "Confidential")

	list := f.listDocuments(t, token, nil)
	got := documentIDs(list)
	if !slices.Contains(got, direct.Id) || !slices.Contains(got, viaGroup.Id) || slices.Contains(got, hidden.Id) {
		t.Fatalf("listed %v", got)
	}

	// The collection's name is not shown to someone who cannot read it.
	for _, item := range list {
		if _, ok := item["breadcrumb"]; ok {
			t.Fatalf("breadcrumb of a shared document: %v", item)
		}
	}

	// A document the user cannot read is not found by its urlId.
	res := f.callTool(t, f.token(t, f.user, "read"), "list_documents", map[string]any{"query": hidden.GetString("urlId")})
	if res.isError() || len(res.texts()) != 1 || res.texts()[0] != "[]" {
		t.Fatalf("private exact match: %v", res.texts())
	}
	got = documentIDs(f.listDocuments(t, f.token(t, f.user, "read"), map[string]any{"query": direct.GetString("urlId")}))
	if !slices.Contains(got, direct.Id) {
		t.Fatalf("exact match listed %v", got)
	}
}

func TestListDocumentsArchived(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	body := map[string]any{"collectionId": c.Id, "title": "Blackberry", "text": "Blackberry", "publish": true}
	doc, archived := f.create(t, f.user, body), f.create(t, f.user, body)
	f.apiOK(t, f.user, "documents.archive", map[string]any{"id": archived.Id})

	// Searches and recent documents both leave archived documents out.
	for _, args := range []map[string]any{{"query": "Blackberry"}, {}} {
		got := documentIDs(f.listDocuments(t, token, args))
		if !slices.Contains(got, doc.Id) || slices.Contains(got, archived.Id) {
			t.Fatalf("%v listed %v", args, got)
		}
		args["includeArchived"] = true
		if got := documentIDs(f.listDocuments(t, token, args)); !slices.Contains(got, archived.Id) {
			t.Fatalf("%v listed %v", args, got)
		}
	}
	list := f.listDocuments(t, token, map[string]any{"query": "Blackberry"})
	if _, ok := list[0]["context"]; !ok {
		t.Fatalf("no context: %v", list[0])
	}
}

func TestListDocumentsRecordsSearches(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	f.document(t, f.user, c, "Metaphysics")

	f.listDocuments(t, token, nil)
	if n, _ := f.app.CountRecords("search_queries"); n != 0 {
		t.Fatalf("recent documents recorded %d searches", n)
	}
	f.listDocuments(t, token, map[string]any{"query": "Metaphysics"})
	q, err := f.app.FindFirstRecordByData("search_queries", "userId", f.user.Id)
	if err != nil || q.GetString("source") != "mcp" || q.GetString("query") != "Metaphysics" {
		t.Fatalf("search query %v, %v", q, err)
	}
}

func TestListDocumentsByOwner(t *testing.T) {
	f := setup(t)
	admin := testutil.User(t, f.app, f.team, "boss@acme.test", "admin")
	token := f.token(t, admin)
	owner := testutil.User(t, f.app, f.team, "owner@acme.test", "member")
	c := f.collection(t, admin, map[string]any{})
	owned := f.document(t, admin, c, "Owned")
	f.apiOK(t, admin, "documents.update", map[string]any{"id": owned.Id, "ownerIds": []string{owner.Id}})
	f.document(t, admin, c, "Not owned")

	if got := documentIDs(f.listDocuments(t, token, map[string]any{"ownerId": owner.Id})); len(got) != 1 || got[0] != owned.Id {
		t.Fatalf("listed %v", got)
	}
}

// --- list_collection_documents ----------------------------------------------

func TestListCollectionDocuments(t *testing.T) {
	f := setup(t)
	c := f.collection(t, f.user, map[string]any{})
	doc := f.document(t, f.user, c, "Text")
	child := f.child(t, f.user, doc)

	tree := f.callTool(t, f.token(t, f.user), "list_collection_documents", map[string]any{"collectionId": c.GetString("urlId")}).list(t)
	if len(tree) != 1 || tree[0]["id"] != doc.Id || !absolute(tree[0]["url"]) {
		t.Fatalf("tree %v", tree)
	}
	children := tree[0]["children"].([]any)
	if len(children) != 1 || children[0].(map[string]any)["id"] != child.Id {
		t.Fatalf("children %v", children)
	}

	outsider := testutil.User(t, f.app, f.team, "outsider@acme.test", "member")
	private := f.collection(t, f.user, map[string]any{"permission": nil})
	if res := f.callTool(t, f.token(t, outsider), "list_collection_documents", map[string]any{"collectionId": private.Id}); !res.isError() {
		t.Fatal("listed a private collection")
	}
}

// --- create_document ----------------------------------------------------------

func TestCreateDocument(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{"name": "Engineering"})

	data := f.callTool(t, token, "create_document", map[string]any{
		"title": "New Document", "text": "Hello world", "collectionId": c.Id, "sourceFileName": "notes.md",
	}).object(t)
	if data["success"] != true || data["title"] != "New Document" || !absolute(data["url"]) || data["breadcrumb"] != "Engineering" {
		t.Fatalf("create: %v", data)
	}
	doc := f.record(t, "documents", data["id"].(string))
	if doc.GetString("outlineCollectionId") != c.Id || doc.GetString("publishedAt") == "" || doc.GetString("text") != "Hello world" {
		t.Fatalf("document %v", doc.FieldsData())
	}
	var meta map[string]string
	if err := doc.UnmarshalJSONField("sourceMetadata", &meta); err != nil || meta["fileName"] != "notes.md" || meta["mimeType"] != "text/markdown" {
		t.Fatalf("sourceMetadata %v, %v", meta, err)
	}

	// The tool converts the text as sent: documentCreator does not make bare
	// embed URLs links, as the documents.create route does.
	const video = "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	data = f.callTool(t, token, "create_document", map[string]any{"title": "Video", "text": video, "collectionId": c.Id}).object(t)
	if got := f.record(t, "documents", data["id"].(string)).GetString("text"); got != video {
		t.Fatalf("text %q", got)
	}

	// Nor does it copy the images of the text to attachments, as the route
	// does with replaceImagesWithAttachments.
	const image = "![pixel](data:image/png;base64,iVBORw0KGgo=)"
	data = f.callTool(t, token, "create_document", map[string]any{"title": "Image", "text": image, "collectionId": c.Id}).object(t)
	if got := f.record(t, "documents", data["id"].(string)).GetString("text"); got != image {
		t.Fatalf("text %q", got)
	}
	if n, err := f.app.CountRecords("attachments"); err != nil || n != 0 {
		t.Fatalf("attachments = %d, %v", n, err)
	}

	// Nested under a parent referenced by id or urlId.
	for _, id := range []string{doc.Id, doc.GetString("urlId")} {
		data := f.callTool(t, token, "create_document", map[string]any{"title": "Child", "text": "Nested", "parentDocumentId": id}).object(t)
		child := f.record(t, "documents", data["id"].(string))
		if child.GetString("parentDocumentId") != doc.Id || child.GetString("outlineCollectionId") != c.Id {
			t.Fatalf("child %v", child.FieldsData())
		}
	}

	// A collection referenced by urlId, as a draft.
	data = f.callTool(t, token, "create_document", map[string]any{"title": "Draft", "collectionId": c.GetString("urlId"), "publish": false}).object(t)
	if d := f.record(t, "documents", data["id"].(string)); d.GetString("outlineCollectionId") != c.Id || d.GetString("publishedAt") != "" {
		t.Fatalf("draft %v", d.FieldsData())
	}

	// A parent decides the collection, so collectionId is not looked up,
	// even "personal" without a personal collection.
	for _, collectionID := range []string{"personal", "abcdefghij"} {
		res := f.callTool(t, token, "create_document", map[string]any{"title": "Child", "parentDocumentId": doc.Id, "collectionId": collectionID})
		if res.isError() {
			t.Fatalf("collectionId %q with a parent: %v", collectionID, res.texts())
		}
		if child := f.record(t, "documents", res.object(t)["id"].(string)); child.GetString("outlineCollectionId") != c.Id {
			t.Fatalf("child %v", child.FieldsData())
		}
	}
}

func TestCreateDocumentPersonal(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)

	// The first use creates the personal collection.
	data := f.callTool(t, token, "create_document", map[string]any{"title": "Personal Document", "collectionId": "personal"}).object(t)
	if data["success"] != true {
		t.Fatalf("create: %v", data)
	}
	personal := f.findPersonal(t, f.user)
	if d := f.record(t, "documents", data["id"].(string)); d.GetString("outlineCollectionId") != personal.Id {
		t.Fatalf("document in %q", d.GetString("outlineCollectionId"))
	}
}

// Ports "creates from HTML and preserves images as attachments" and the
// html case of "creates %s nested under a parent document referenced by
// urlId". The stub converts the HTML as markdown, or to its ImportContent.
func TestCreateDocumentFromHTML(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{"name": "Engineering"})

	t.Run("creates from HTML and preserves images as attachments", func(t *testing.T) {
		const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
		f.content.ImportContent = []byte(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hello HTML"}]},` +
			`{"type":"paragraph","content":[{"type":"image","attrs":{"src":"data:image/png;base64,` + png + `","alt":"chart"}}]}]}`)
		defer func() { f.content.ImportContent = nil }()

		res := f.callTool(t, token, "create_document", map[string]any{
			"title": "HTML Document", "text": `<p>Hello HTML</p><img alt="chart" src="data:image/png;base64,` + png + `">`,
			"format": "html", "collectionId": c.Id,
		})
		if res.isError() {
			t.Fatalf("create_document: %v", res.texts())
		}
		data := res.object(t)
		if data["success"] != true || data["title"] != "HTML Document" {
			t.Fatalf("create: %v", data)
		}
		if n, _ := f.app.CountRecords("attachments", dbx.HashExp{"teamId": f.team.Id, "userId": f.user.Id, "contentType": "image/png"}); n != 1 {
			t.Fatalf("%d image attachments", n)
		}
		doc := f.record(t, "documents", data["id"].(string))
		if doc.GetString("outlineCollectionId") != c.Id || doc.GetString("publishedAt") == "" || doc.GetString("state") == "" ||
			!strings.Contains(doc.GetString("text"), "Hello HTML") || !strings.Contains(doc.GetString("text"), "/api/attachments.redirect?id=") {
			t.Fatalf("document %v", doc.FieldsData())
		}
		var meta map[string]string
		if err := doc.UnmarshalJSONField("sourceMetadata", &meta); err != nil || meta["fileName"] != "document.html" || meta["mimeType"] != "text/html" {
			t.Fatalf("sourceMetadata %v, %v", meta, err)
		}
	})

	t.Run("creates html nested under a parent document referenced by urlId", func(t *testing.T) {
		parent := f.document(t, f.user, c, "Parent")
		res := f.callTool(t, token, "create_document", map[string]any{
			"title": "Child Document", "text": "<p>Nested content</p>", "format": "html", "parentDocumentId": parent.GetString("urlId"),
		})
		if res.isError() {
			t.Fatalf("create_document: %v", res.texts())
		}
		child := f.record(t, "documents", res.object(t)["id"].(string))
		if child.GetString("parentDocumentId") != parent.Id || child.GetString("outlineCollectionId") != c.Id {
			t.Fatalf("child %v", child.FieldsData())
		}
	})

	t.Run("takes the title from the HTML when none is sent", func(t *testing.T) {
		data := f.callTool(t, token, "create_document", map[string]any{
			"text": "# Converted title\n\nBody", "format": "html", "collectionId": c.Id, "sourceFileName": "page.html",
		}).object(t)
		doc := f.record(t, "documents", data["id"].(string))
		var meta map[string]string
		_ = doc.UnmarshalJSONField("sourceMetadata", &meta)
		if doc.GetString("title") != "Converted title" || meta["fileName"] != "page.html" {
			t.Fatalf("document %v", doc.FieldsData())
		}
	})

	t.Run("deletes the copied images when the document is not created", func(t *testing.T) {
		const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
		f.content.ImportContent = []byte(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"image","attrs":{"src":"data:image/png;base64,` + png + `"}}]}]}`)
		defer func() { f.content.ImportContent = nil }()
		before, _ := f.app.CountRecords("attachments", dbx.HashExp{"userId": f.user.Id})

		// The owners are checked after the conversion.
		res := f.callTool(t, token, "create_document", map[string]any{
			"title": "Owned", "text": "<p></p>", "format": "html", "collectionId": c.Id, "ownerIds": []string{uuid.NewString()},
		})
		if !res.isError() {
			t.Fatalf("expected an error, got %v", res.texts())
		}
		if after, _ := f.app.CountRecords("attachments", dbx.HashExp{"userId": f.user.Id}); after != before {
			t.Fatalf("%d copied images left", after-before)
		}
	})

	t.Run("reports a failed conversion", func(t *testing.T) {
		f.content.ImportError = &content.Error{Status: http.StatusBadRequest, Message: "Could not parse HTML"}
		defer func() { f.content.ImportError = nil }()
		before, _ := f.app.CountRecords("documents", dbx.HashExp{"createdById": f.user.Id})
		res := f.callTool(t, token, "create_document", map[string]any{"title": "Broken", "text": "<p>", "format": "html", "collectionId": c.Id})
		if !res.isError() || !strings.Contains(res.texts()[0], "Could not parse HTML") {
			t.Fatalf("expected the conversion error, got %v", res.texts())
		}
		if after, _ := f.app.CountRecords("documents", dbx.HashExp{"createdById": f.user.Id}); after != before {
			t.Fatalf("%d documents created", after-before)
		}
	})
}

// Ports "creates from a template", "defaults the title to the template
// title" and "does not allow creating from a template the user cannot
// access".
func TestCreateDocumentFromTemplate(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	template := f.template(t, f.user, c, "Content from the template")

	data := f.callTool(t, token, "create_document", map[string]any{"title": "From Template", "collectionId": c.Id, "templateId": template["id"]}).object(t)
	if data["success"] != true || data["title"] != "From Template" {
		t.Fatalf("create: %v", data)
	}
	d := f.record(t, "documents", data["id"].(string))
	if d.GetString("templateId") != template["id"] || !strings.Contains(d.GetString("text"), "Content from the template") {
		t.Fatalf("document %v", d.FieldsData())
	}

	// By urlId, with the template's title.
	data = f.callTool(t, token, "create_document", map[string]any{"collectionId": c.Id, "templateId": template["urlId"]}).object(t)
	if data["success"] != true || data["title"] != template["title"] {
		t.Fatalf("create with the template's title: %v", data)
	}
	if d := f.record(t, "documents", data["id"].(string)); d.GetString("templateId") != template["id"] {
		t.Fatalf("expected the template's uuid as templateId, got %q", d.GetString("templateId"))
	}

	// A template in a collection the user cannot read.
	other := testutil.User(t, f.app, f.team, "other@acme.test", "member")
	hidden := f.template(t, other, f.collection(t, other, map[string]any{}), "Hidden")
	if res := f.callTool(t, token, "create_document", map[string]any{"title": "From Template", "collectionId": c.Id, "templateId": hidden["id"]}); !res.isError() {
		t.Fatalf("created from a hidden template: %v", res.texts())
	}
}

func TestCreateDocumentViewer(t *testing.T) {
	f := setup(t)
	viewer := testutil.User(t, f.app, f.team, "viewer@acme.test", "viewer")
	token := f.token(t, viewer)
	c := f.collection(t, f.user, map[string]any{"permission": "read_write"})

	for _, args := range []map[string]any{
		{"title": "Viewer Draft", "text": "Should not be created", "publish": false},
		{"title": "Viewer Document", "collectionId": c.Id},
	} {
		if res := f.callTool(t, token, "create_document", args); !res.isError() {
			t.Fatalf("a viewer created %v", args)
		}
	}
	if n, _ := f.app.CountRecords("documents", dbx.HashExp{"createdById": viewer.Id}); n != 0 {
		t.Fatalf("%d documents created", n)
	}
}

// --- update_document ----------------------------------------------------------

func TestUpdateDocumentEditParameters(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	doc := f.document(t, f.user, c, "original content")

	for _, tc := range []struct {
		args  map[string]any
		field string
	}{
		{map[string]any{"findText": "original", "text": "replacement"}, "findText"},
		{map[string]any{"editMode": "replace", "findText": "original", "text": "replacement"}, "findText"},
		{map[string]any{"editMode": "replace", "findText": " ", "text": "replacement"}, "findText"},
		{map[string]any{"editMode": "patch", "findText": "original"}, "text"},
		{map[string]any{"editMode": "patch", "text": "replacement"}, "findText"},
		{map[string]any{"editMode": "patch", "findText": "", "text": "replacement"}, "findText"},
		{map[string]any{"editMode": "append"}, "text"},
		{map[string]any{"editMode": "append", "text": ""}, "text"},
		{map[string]any{"editMode": "prepend"}, "text"},
		{map[string]any{"editMode": "prepend", "text": ""}, "text"},
	} {
		tc.args["id"], tc.args["title"] = doc.Id, "Must not change"
		res := f.callTool(t, token, "update_document", tc.args)
		if !res.isError() || !strings.Contains(res.texts()[0], tc.field) || !strings.Contains(res.texts()[0], "editMode") {
			t.Fatalf("%v: %v", tc.args, res.texts())
		}
		after := f.reload(t, doc)
		if after.GetString("title") != doc.GetString("title") || after.GetString("text") != doc.GetString("text") || after.GetInt("revisionCount") != doc.GetInt("revisionCount") {
			t.Fatalf("%v changed the document: %v", tc.args, after.FieldsData())
		}
	}

	// An empty findText is left out, so it does not stop a replace.
	for _, mode := range []any{nil, "replace"} {
		args := map[string]any{"id": doc.Id, "findText": "", "text": "replacement content"}
		if mode != nil {
			args["editMode"] = mode
		}
		if res := f.callTool(t, token, "update_document", args); res.isError() {
			t.Fatalf("%v: %v", args, res.texts())
		}
		if got := f.reload(t, doc).GetString("text"); got != "replacement content" {
			t.Fatalf("text %q", got)
		}
		f.apiOK(t, f.user, "documents.update", map[string]any{"id": doc.Id, "text": "original content"})
	}

	// findText is accepted with append and prepend, as by the API.
	for _, mode := range []string{"append", "prepend"} {
		res := f.callTool(t, token, "update_document", map[string]any{"id": doc.Id, "editMode": mode, "findText": "original", "text": "added content"})
		if res.isError() {
			t.Fatalf("%s: %v", mode, res.texts())
		}
		if got := f.reload(t, doc).GetString("text"); !strings.Contains(got, "added content") || !strings.Contains(got, "original content") {
			t.Fatalf("%s: text %q", mode, got)
		}
		f.apiOK(t, f.user, "documents.update", map[string]any{"id": doc.Id, "text": "original content"})
	}
	f.apiOK(t, f.user, "documents.update", map[string]any{"id": doc.Id, "text": "the original sentence"})

	// An empty patch deletes what it matches.
	if res := f.callTool(t, token, "update_document", map[string]any{"id": doc.Id, "editMode": "patch", "findText": "original ", "text": ""}); res.isError() {
		t.Fatal(res.texts())
	}
	if got := f.reload(t, doc).GetString("text"); got != "the sentence" {
		t.Fatalf("text %q", got)
	}
}

func TestUpdateDocument(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{"name": "Engineering"})
	doc := f.document(t, f.user, c, "the original sentence")

	res := f.callTool(t, token, "update_document", map[string]any{"id": doc.Id, "title": "Updated Title", "text": "Updated content"})
	data := res.object(t)
	if data["success"] != true || data["title"] != "Updated Title" || !absolute(data["url"]) || data["breadcrumb"] != "Engineering" || len(res.texts()) != 1 {
		t.Fatalf("update: %v", res.texts())
	}
	if got := f.reload(t, doc).GetString("text"); got != "Updated content" {
		t.Fatalf("text %q", got)
	}

	// A patch answers with the document and its resulting text.
	res = f.callTool(t, token, "update_document", map[string]any{"id": doc.Id, "editMode": "patch", "findText": "Updated", "text": "Patched"})
	if res.isError() || len(res.texts()) != 2 || res.texts()[1] != "Patched content" {
		t.Fatalf("patch: %v", res.texts())
	}
	if meta := res.object(t); meta["breadcrumb"] != "Engineering" || !absolute(meta["document"].(map[string]any)["url"]) {
		t.Fatalf("patch metadata %v", meta)
	}

	// Writes that change nothing fail.
	for _, args := range []map[string]any{{"id": doc.Id}, {"id": doc.Id, "title": "Updated Title"}} {
		res := f.callTool(t, token, "update_document", args)
		if !res.isError() || !strings.Contains(res.texts()[0], "The update resulted in no changes to the document") {
			t.Fatalf("%v: %v", args, res.texts())
		}
	}

	// Someone who may not update the document is told so, not that nothing
	// changed.
	outsider := testutil.User(t, f.app, f.team, "outsider@acme.test", "viewer")
	if res := f.callTool(t, f.token(t, outsider), "update_document", map[string]any{"id": doc.Id}); !res.isError() || strings.Contains(res.texts()[0], "no changes") {
		t.Fatalf("outsider: %v", res.texts())
	}

	// A collection is left out when nothing is published, as it is unused.
	if res := f.callTool(t, token, "update_document", map[string]any{"id": doc.Id, "title": "Renamed elsewhere", "collectionId": "abcdefghij"}); res.isError() {
		t.Fatal(res.texts())
	}
	if res := f.callTool(t, token, "update_document", map[string]any{"id": doc.Id, "title": "Renamed", "collectionId": "personal"}); res.isError() {
		t.Fatal(res.texts())
	}
	if d := f.reload(t, doc); d.GetString("title") != "Renamed" || d.GetString("outlineCollectionId") != c.Id {
		t.Fatalf("document %v", d.FieldsData())
	}
	if n, _ := f.app.CountRecords("collections", dbx.HashExp{"ownerId": f.user.Id}); n != 0 {
		t.Fatalf("%d personal collections", n)
	}
}

func TestUpdateDocumentPublish(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})

	draft := f.draft(t, f.user)
	if res := f.callTool(t, token, "update_document", map[string]any{"id": draft.Id, "publish": true, "collectionId": c.GetString("urlId")}); res.isError() {
		t.Fatal(res.texts())
	}
	if d := f.reload(t, draft); d.GetString("outlineCollectionId") != c.Id || d.GetString("publishedAt") == "" {
		t.Fatalf("published %v", d.FieldsData())
	}

	draft = f.draft(t, f.user)
	if res := f.callTool(t, token, "update_document", map[string]any{"id": draft.Id, "publish": true, "collectionId": "personal"}); res.isError() {
		t.Fatal(res.texts())
	}
	if d := f.reload(t, draft); d.GetString("outlineCollectionId") != f.findPersonal(t, f.user).Id || d.GetString("publishedAt") == "" {
		t.Fatalf("published %v", d.FieldsData())
	}

	// Unpublishing.
	doc := f.document(t, f.user, c, "Text")
	data := f.callTool(t, token, "update_document", map[string]any{"id": doc.Id, "publish": false}).object(t)
	if data["success"] != true || data["id"] != doc.Id || f.reload(t, doc).GetString("publishedAt") != "" {
		t.Fatalf("unpublish: %v", data)
	}
	parent := f.document(t, f.user, c, "Parent")
	f.child(t, f.user, parent)
	if res := f.callTool(t, token, "update_document", map[string]any{"id": parent.Id, "publish": false}); !res.isError() {
		t.Fatal("unpublished a document with children")
	}

	// A viewer cannot publish their draft into a collection.
	viewer := testutil.User(t, f.app, f.team, "viewer@acme.test", "viewer")
	open := f.collection(t, f.user, map[string]any{"permission": "read_write"})
	viewerDraft := testutil.Save(t, f.app, "documents", map[string]any{
		"teamId": f.team.Id, "createdById": viewer.Id, "lastModifiedById": viewer.Id, "title": "Viewer draft",
	})
	if res := f.callTool(t, f.token(t, viewer), "update_document", map[string]any{"id": viewerDraft.Id, "publish": true, "collectionId": open.Id}); !res.isError() {
		t.Fatal("a viewer published")
	}
	if d := f.reload(t, viewerDraft); d.GetString("outlineCollectionId") != "" || d.GetString("publishedAt") != "" {
		t.Fatalf("draft %v", d.FieldsData())
	}
}

// --- move_document ------------------------------------------------------------

func TestMoveDocument(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c1 := f.collection(t, f.user, map[string]any{})
	c2 := f.collection(t, f.user, map[string]any{"name": "Destination"})
	doc := f.document(t, f.user, c1, "Text")

	data := f.callTool(t, token, "move_document", map[string]any{"id": doc.Id, "collectionId": c2.Id}).object(t)
	if data["success"] != true || data["id"] != doc.Id || data["breadcrumb"] != "Destination" || f.reload(t, doc).GetString("outlineCollectionId") != c2.Id {
		t.Fatalf("move: %v", data)
	}
	if res := f.callTool(t, token, "move_document", map[string]any{"id": doc.Id, "collectionId": c1.GetString("urlId")}); res.isError() || f.reload(t, doc).GetString("outlineCollectionId") != c1.Id {
		t.Fatalf("move by urlId: %v", res.texts())
	}

	stranger := f.stranger(t)
	strangerToken := f.token(t, stranger)
	for _, ref := range []func(*core.Record) string{func(r *core.Record) string { return r.Id }, func(r *core.Record) string { return r.GetString("urlId") }} {
		parent := f.document(t, f.user, c1, "Parent")
		child := f.document(t, f.user, c1, "Child")
		data := f.callTool(t, token, "move_document", map[string]any{"id": child.Id, "parentDocumentId": ref(parent)}).object(t)
		if data["id"] != child.Id || f.reload(t, child).GetString("parentDocumentId") != parent.Id {
			t.Fatalf("move under a parent: %v", data)
		}
		if res := f.callTool(t, token, "move_document", map[string]any{"id": parent.Id, "parentDocumentId": ref(parent)}); !res.isError() || !strings.Contains(res.texts()[0], "inside itself") {
			t.Fatalf("nested in itself: %v", res.texts())
		}

		// Someone who may not move the document is told so first.
		if res := f.callTool(t, strangerToken, "move_document", map[string]any{"id": parent.Id, "parentDocumentId": parent.Id}); !res.isError() || strings.Contains(res.texts()[0], "inside itself") {
			t.Fatalf("stranger nested in itself: %v", res.texts())
		}
	}

	if res := f.callTool(t, token, "move_document", map[string]any{"id": doc.Id}); !res.isError() || !strings.Contains(res.texts()[0], "Either collectionId or parentDocumentId is required") {
		t.Fatalf("no destination: %v", res.texts())
	}

	// Someone who may not move the document is refused before their
	// personal collection is created, as the Node tool authorizes the move
	// first.
	if res := f.callTool(t, strangerToken, "move_document", map[string]any{"id": doc.Id, "collectionId": "personal"}); !res.isError() {
		t.Fatal("a stranger moved the document")
	}
	if n, err := f.app.CountRecords("collections", dbx.HashExp{"ownerId": stranger.Id}); err != nil || n != 0 {
		t.Fatalf("%d personal collections for the stranger: %v", n, err)
	}

	if res := f.callTool(t, token, "move_document", map[string]any{"id": doc.Id, "collectionId": "personal"}); res.isError() || f.reload(t, doc).GetString("outlineCollectionId") != f.findPersonal(t, f.user).Id {
		t.Fatalf("move to the personal collection: %v", res.texts())
	}
}

// --- restore_document ---------------------------------------------------------

func TestRestoreDocument(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	source := f.collection(t, f.user, map[string]any{})
	destination := f.collection(t, f.user, map[string]any{})

	archived := f.document(t, f.user, source, "Text")
	f.apiOK(t, f.user, "documents.archive", map[string]any{"id": archived.Id})
	data := f.callTool(t, token, "restore_document", map[string]any{"id": archived.Id}).object(t)
	if data["success"] != true || data["id"] != archived.Id || f.reload(t, archived).GetString("archivedAt") != "" {
		t.Fatalf("restore archived: %v", data)
	}

	trashed := f.document(t, f.user, source, "Text")
	f.apiOK(t, f.user, "documents.delete", map[string]any{"id": trashed.Id})
	if res := f.callTool(t, token, "restore_document", map[string]any{"id": trashed.Id}); res.isError() || f.reload(t, trashed).GetString("deletedAt") != "" {
		t.Fatalf("restore trashed: %v", res.texts())
	}

	f.apiOK(t, f.user, "documents.archive", map[string]any{"id": archived.Id})
	if res := f.callTool(t, token, "restore_document", map[string]any{"id": archived.Id, "collectionId": destination.GetString("urlId")}); res.isError() || f.reload(t, archived).GetString("outlineCollectionId") != destination.Id {
		t.Fatalf("restore elsewhere: %v", res.texts())
	}

	res := f.callTool(t, token, "restore_document", map[string]any{"id": archived.Id})
	if !res.isError() || !strings.Contains(res.texts()[0], "not archived or trashed") {
		t.Fatalf("restore active: %v", res.texts())
	}
}

func TestRestoreDocumentDenied(t *testing.T) {
	f := setup(t)
	c := f.collection(t, f.user, map[string]any{})
	doc := f.document(t, f.user, c, "Text")
	viewer := testutil.User(t, f.app, f.team, "viewer@acme.test", "viewer")
	f.apiOK(t, f.user, "documents.add_user", map[string]any{"id": doc.Id, "userId": viewer.Id, "permission": "read_write"})
	f.apiOK(t, f.user, "documents.archive", map[string]any{"id": doc.Id})
	if res := f.callTool(t, f.token(t, viewer), "restore_document", map[string]any{"id": doc.Id}); !res.isError() || f.reload(t, doc).GetString("archivedAt") == "" {
		t.Fatalf("a viewer restored: %v", res.texts())
	}

	// A document of another workspace answers as one that does not exist.
	token := f.token(t, f.stranger(t))
	foreign := f.callTool(t, token, "restore_document", map[string]any{"id": doc.Id})
	unknown := f.callTool(t, token, "restore_document", map[string]any{"id": uuid.NewString()})
	if !foreign.isError() || !slices.Equal(foreign.texts(), unknown.texts()) {
		t.Fatalf("foreign %v, unknown %v", foreign.texts(), unknown.texts())
	}
}

// --- delete_document ----------------------------------------------------------

func TestDeleteDocument(t *testing.T) {
	f := setup(t)
	token, strangerToken := f.token(t, f.user), f.token(t, f.stranger(t))
	c := f.collection(t, f.user, map[string]any{})
	type reasonWant struct {
		reason reasonCase
		want   string
	}
	for _, archive := range []bool{false, true} {
		for _, tc := range []reasonWant{
			{reasonCase{omit: true}, ""},
			{reasonCase{value: "  Replaced by a new guide.  "}, "Replaced by a new guide."},
			{reasonCase{value: nil}, ""},
			{reasonCase{value: "   "}, ""},
		} {
			doc := f.document(t, f.user, c, "Text")
			res := f.callTool(t, token, "delete_document", tc.reason.args(map[string]any{"id": doc.Id, "archive": archive}))
			if res.isError() || res.object(t)["success"] != true {
				t.Fatalf("archive=%v reason=%+v: %v", archive, tc.reason, res.texts())
			}
			doc = f.reload(t, doc)
			if doc.GetString("deprecatedReason") != tc.want {
				t.Fatalf("reason %q, want %q", doc.GetString("deprecatedReason"), tc.want)
			}
			if field := map[bool]string{false: "deletedAt", true: "archivedAt"}[archive]; doc.GetString(field) == "" {
				t.Fatalf("archive=%v: %s not set", archive, field)
			}
		}

		doc := f.document(t, f.user, c, "Text")
		res := f.callTool(t, token, "delete_document", map[string]any{"id": doc.Id, "archive": archive, "reason": strings.Repeat("x", 2001)})
		if !res.isError() {
			t.Fatal("accepted an oversized reason")
		}
		if res := f.callTool(t, strangerToken, "delete_document", map[string]any{"id": doc.Id, "archive": archive, "reason": "No longer needed"}); !res.isError() {
			t.Fatal("someone else deleted the document")
		}
		doc = f.reload(t, doc)
		if doc.GetString("deprecatedReason") != "" || doc.GetString("archivedAt") != "" || doc.GetString("deletedAt") != "" {
			t.Fatalf("document changed: %v", doc.FieldsData())
		}
	}

	// Deleting an archived document keeps its reason unless one is given.
	for _, tc := range []reasonWant{
		{reasonCase{omit: true}, "Archived reason"},
		{reasonCase{value: nil}, ""},
		{reasonCase{value: "   "}, ""},
	} {
		doc := f.document(t, f.user, c, "Text")
		f.apiOK(t, f.user, "documents.archive", map[string]any{"id": doc.Id, "reason": "Archived reason"})
		if res := f.callTool(t, token, "delete_document", tc.reason.args(map[string]any{"id": doc.Id})); res.isError() {
			t.Fatalf("reason %+v: %v", tc.reason, res.texts())
		}
		doc = f.reload(t, doc)
		if doc.GetString("deletedAt") == "" || doc.GetString("deprecatedReason") != tc.want {
			t.Fatalf("reason %+v: %v", tc.reason, doc.FieldsData())
		}
	}
}

// --- owners -------------------------------------------------------------------

func TestDocumentOwners(t *testing.T) {
	f := setup(t)
	owner := testutil.User(t, f.app, f.team, "owner@acme.test", "member")

	data := f.callTool(t, f.token(t, f.user), "create_document", map[string]any{"title": "Owned", "publish": false, "ownerIds": []string{owner.Id}}).object(t)
	if got := f.record(t, "documents", data["id"].(string)).GetStringSlice("ownerIds"); !slices.Equal(got, []string{owner.Id}) {
		t.Fatalf("owners %v", got)
	}

	admin := testutil.User(t, f.app, f.team, "boss@acme.test", "admin")
	doc := f.draft(t, admin)
	if res := f.callTool(t, f.token(t, admin), "update_document", map[string]any{"id": doc.Id, "ownerIds": []string{owner.Id}}); res.isError() {
		t.Fatal(res.texts())
	}
	if got := f.reload(t, doc).GetStringSlice("ownerIds"); !slices.Equal(got, []string{owner.Id}) {
		t.Fatalf("owners %v", got)
	}
	m, err := f.app.FindFirstRecordByFilter("user_permissions", "documentId = {:d} && userId = {:u}", map[string]any{"d": doc.Id, "u": owner.Id})
	if err != nil || m.GetString("permission") != "admin" {
		t.Fatalf("owner membership %v, %v", m, err)
	}

	// Without managing owners.
	c := f.collection(t, admin, map[string]any{"permission": "read_write"})
	other := f.document(t, admin, c, "Text")
	if res := f.callTool(t, f.token(t, f.user), "update_document", map[string]any{"id": other.Id, "ownerIds": []string{owner.Id}}); !res.isError() {
		t.Fatal("changed owners without permission")
	}
	if got := f.reload(t, other).GetStringSlice("ownerIds"); len(got) != 0 {
		t.Fatalf("owners %v", got)
	}

	// Owners are authorized before the personal collection is created, as
	// the Node tool does.
	shared := f.draft(t, admin)
	f.apiOK(t, admin, "documents.add_user", map[string]any{"id": shared.Id, "userId": f.user.Id, "permission": "read_write"})
	if res := f.callTool(t, f.token(t, f.user), "update_document", map[string]any{"id": shared.Id, "publish": true, "collectionId": "personal", "ownerIds": []string{owner.Id}}); !res.isError() {
		t.Fatal("changed owners without permission")
	}
	if n, err := f.app.CountRecords("collections", dbx.HashExp{"ownerId": f.user.Id}); err != nil || n != 0 {
		t.Fatalf("%d personal collections: %v", n, err)
	}
}

// --- scopes ---------------------------------------------------------------------

// A token scoped to the method a tool is listed for reaches the routes the
// tool calls, as the Node tools call commands that no route scope limits.
func TestDocumentToolsScopedToken(t *testing.T) {
	f := setup(t)
	c := f.collection(t, f.user, map[string]any{})
	listed := f.document(t, f.user, c, "Text")

	got := documentIDs(f.listDocuments(t, f.token(t, f.user, "/api/documents.list"), nil))
	if !slices.Contains(got, listed.Id) {
		t.Fatalf("listed %v", got)
	}

	doc := f.document(t, f.user, c, "Text")
	if res := f.callTool(t, f.token(t, f.user, "/api/documents.update"), "update_document", map[string]any{"id": doc.Id, "publish": false}); res.isError() {
		t.Fatalf("unpublish: %v", res.texts())
	}
	if f.reload(t, doc).GetString("publishedAt") != "" {
		t.Fatal("not unpublished")
	}

	archived := f.document(t, f.user, c, "Text")
	if res := f.callTool(t, f.token(t, f.user, "/api/documents.delete"), "delete_document", map[string]any{"id": archived.Id, "archive": true}); res.isError() {
		t.Fatalf("archive: %v", res.texts())
	}
	if f.reload(t, archived).GetString("archivedAt") == "" {
		t.Fatal("not archived")
	}
}

// --- authentication type --------------------------------------------------------

// The tools' changes are recorded as made through MCP.
func TestDocumentEventsAuthType(t *testing.T) {
	f := setup(t)
	c := f.collection(t, f.user, map[string]any{})
	data := f.callTool(t, f.token(t, f.user), "create_document", map[string]any{"title": "Doc", "collectionId": c.Id}).object(t)
	seen := 0
	for _, e := range f.events.All() {
		if e.DocumentID != data["id"] {
			continue
		}
		seen++
		if e.AuthType != "mcp" {
			t.Fatalf("event %s with authType %q", e.Name, e.AuthType)
		}
	}
	if seen == 0 {
		t.Fatal("no events")
	}
}
