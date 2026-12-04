package mcp_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests port the tests of server/mcp/tools: attachments, collections,
// comments, fetch and templates. The markdown conversions that need the
// editor schema run in the sidecar; here content.Stub stands in.

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

// collection creates a collection through the API as user.
func (f *fixture) collection(t *testing.T, user *core.Record, body map[string]any) *core.Record {
	t.Helper()
	if body["name"] == nil {
		body["name"] = "Collection " + nextName()
	}
	data := f.as(t, user).Post("/api/collections.create", body).Expect(t, http.StatusOK).Data()
	return f.record(t, "collections", data["id"].(string))
}

// create creates a document through the API as user.
func (f *fixture) create(t *testing.T, user *core.Record, body map[string]any) *core.Record {
	t.Helper()
	data := f.as(t, user).Post("/api/documents.create", body).Expect(t, http.StatusOK).Data()
	return f.record(t, "documents", data["id"].(string))
}

// document creates a published document through the API as user.
func (f *fixture) document(t *testing.T, user, collection *core.Record, text string) *core.Record {
	t.Helper()
	return f.create(t, user, map[string]any{"collectionId": collection.Id, "title": "Doc " + nextName(), "text": text, "publish": true})
}

// stranger is an admin of another workspace.
func (f *fixture) stranger(t *testing.T) *core.Record {
	t.Helper()
	return testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "stranger@other.test", "admin")
}

// comment creates a comment through the API as user.
func (f *fixture) comment(t *testing.T, user, doc *core.Record, body map[string]any) *core.Record {
	t.Helper()
	body["documentId"] = doc.Id
	if body["text"] == nil {
		body["text"] = "A comment"
	}
	data := f.as(t, user).Post("/api/comments.create", body).Expect(t, http.StatusOK).Data()
	return f.record(t, "comments", data["id"].(string))
}

func (f *fixture) record(t *testing.T, collection, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (f *fixture) reload(t *testing.T, rec *core.Record) *core.Record {
	t.Helper()
	return f.record(t, rec.Collection().Name, rec.Id)
}

var names int

func nextName() string {
	names++
	return strings.Repeat("x", names%5) + time.Now().Format("150405.000000")
}

// object is the first content block of a result, as JSON.
func (r toolResult) object(t *testing.T) map[string]any {
	t.Helper()
	texts := r.texts()
	if len(texts) == 0 {
		t.Fatalf("no content: %+v", r)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(texts[0]), &out); err != nil {
		t.Fatalf("content %q: %v", texts[0], err)
	}
	return out
}

func (r toolResult) isError() bool { return r.Error != nil || r.Result != nil && r.Result.IsError }

func ids(items []map[string]any) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i], _ = item["id"].(string)
	}
	return out
}

// findPersonal is the personal collection that first use created for user.
func (f *fixture) findPersonal(t *testing.T, user *core.Record) *core.Record {
	t.Helper()
	c, err := f.app.FindFirstRecordByFilter("collections", "ownerId = {:user}", dbx.Params{"user": user.Id})
	if err != nil {
		t.Fatalf("no personal collection for %s: %v", user.Id, err)
	}
	return c
}

// personal seeds a personal collection of user directly, where Outline
// creates one on first use.
func (f *fixture) personal(t *testing.T, user *core.Record) *core.Record {
	t.Helper()
	c := f.collection(t, user, map[string]any{"name": "Personal"})
	c.Set("ownerId", user.Id)
	if err := f.app.Save(c); err != nil {
		t.Fatal(err)
	}
	return c
}

func absolute(v any) bool {
	s, _ := v.(string)
	return strings.HasPrefix(s, "https://")
}

// --- collections ------------------------------------------------------------

func TestListCollections(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	design := f.collection(t, f.user, map[string]any{"name": "Product Design"})
	other := f.collection(t, f.user, map[string]any{"name": "Something else"})

	personal := f.personal(t, f.user)

	stranger := f.stranger(t)
	foreign := f.collection(t, stranger, map[string]any{})

	list := f.callTool(t, token, "list_collections", nil).list(t)
	got := ids(list)
	if !slices.Contains(got, design.Id) || slices.Contains(got, foreign.Id) {
		t.Fatalf("listed %v", got)
	}
	for _, c := range list {
		if !absolute(c["url"]) {
			t.Fatalf("url %v is not absolute", c["url"])
		}
		if _, ok := c["data"]; ok {
			t.Fatalf("collection %v", c)
		}
		if want := c["id"] == personal.Id; c["isPersonal"] != want {
			t.Fatalf("isPersonal of %v = %v", c["id"], c["isPersonal"])
		}
	}

	got = ids(f.callTool(t, token, "list_collections", map[string]any{"query": "duct des"}).list(t))
	if !slices.Contains(got, design.Id) || slices.Contains(got, other.Id) {
		t.Fatalf("query listed %v", got)
	}

	// A query naming a collection's urlId puts it first.
	got = ids(f.callTool(t, token, "list_collections", map[string]any{"query": other.GetString("urlId")}).list(t))
	if len(got) != 1 || got[0] != other.Id {
		t.Fatalf("urlId query listed %v", got)
	}
}

func TestCreateCollection(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	res := f.callTool(t, token, "create_collection", map[string]any{
		"name": "Test Collection", "description": "A **test** description", "icon": "rocket", "color": "#FF0000",
	})
	data := res.object(t)
	if data["success"] != true || data["name"] != "Test Collection" || !absolute(data["url"]) {
		t.Fatalf("create: %v", data)
	}
	c := f.record(t, "collections", data["id"].(string))
	if c.GetString("description") != "A **test** description" || c.GetString("icon") != "rocket" ||
		c.GetString("color") != "#FF0000" || c.GetString("permission") != "" {
		t.Fatalf("collection %v", c.FieldsData())
	}

	// Collection.build leaves the sort to the column default, by title.
	var sort map[string]any
	if err := c.UnmarshalJSONField("sort", &sort); err != nil || sort["field"] != "title" || sort["direction"] != "asc" {
		t.Fatalf("sort = %v (%v), want title asc", sort, err)
	}
}

func TestCollectionOwners(t *testing.T) {
	f := setup(t)
	admin := testutil.User(t, f.app, f.team, "boss@acme.test", "admin")
	token := f.token(t, admin)
	owner := testutil.User(t, f.app, f.team, "owner@acme.test", "member")
	other := testutil.User(t, f.app, f.team, "other@acme.test", "member")

	data := f.callTool(t, token, "create_collection", map[string]any{"name": "Owned", "ownerIds": []string{owner.Id}}).object(t)
	c := f.record(t, "collections", data["id"].(string))
	if got := c.GetStringSlice("ownerIds"); len(got) != 1 || got[0] != owner.Id {
		t.Fatalf("owners %v", got)
	}
	if res := f.callTool(t, token, "update_collection", map[string]any{"id": c.Id, "ownerIds": []string{other.Id}}); res.isError() {
		t.Fatalf("update owners: %v", res.texts())
	}
	if got := f.reload(t, c).GetStringSlice("ownerIds"); len(got) != 1 || got[0] != other.Id {
		t.Fatalf("owners after update %v", got)
	}
	m, err := f.app.FindFirstRecordByFilter("user_permissions", "outlineCollectionId = {:c} && userId = {:u}", map[string]any{"c": c.Id, "u": other.Id})
	if err != nil || m.GetString("permission") != "admin" {
		t.Fatalf("owner membership %v, %v", m, err)
	}

	// Only those who may manage owners change them, even to the same list.
	res := f.callTool(t, f.token(t, f.user), "update_collection", map[string]any{"id": c.Id, "ownerIds": []string{other.Id}})
	if !res.isError() || strings.Contains(res.texts()[0], "no changes") {
		t.Fatalf("member set owners: %v", res.texts())
	}
}

func TestUpdateCollection(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{"name": "Before"})

	data := f.callTool(t, token, "update_collection", map[string]any{
		"id": c.Id, "name": "Updated Name", "description": "Updated description",
	}).object(t)
	if data["success"] != true || data["name"] != "Updated Name" || !absolute(data["url"]) {
		t.Fatalf("update: %v", data)
	}
	if got := f.reload(t, c).GetString("description"); got != "Updated description" {
		t.Fatalf("description %q", got)
	}

	for _, args := range []map[string]any{{"id": c.Id}, {"id": c.Id, "name": "Updated Name"}} {
		res := f.callTool(t, token, "update_collection", args)
		if !res.isError() || !strings.Contains(res.texts()[0], "The update resulted in no changes to the collection") {
			t.Fatalf("%v: %v", args, res.texts())
		}
	}

	// Someone who may not update the collection is told so, not that
	// nothing changed.
	viewer := testutil.User(t, f.app, f.team, "viewer@acme.test", "viewer")
	res := f.callTool(t, f.token(t, viewer), "update_collection", map[string]any{"id": c.Id})
	if !res.isError() || strings.Contains(res.texts()[0], "no changes") {
		t.Fatalf("viewer: %v", res.texts())
	}

	personal := f.personal(t, f.user)
	if res := f.callTool(t, token, "update_collection", map[string]any{"id": personal.Id, "name": "Notes"}); !res.isError() {
		t.Fatal("renamed a personal collection")
	}
	if got := f.reload(t, personal).GetString("name"); got != "Personal" {
		t.Fatalf("personal collection renamed to %q", got)
	}
}

// reasonCase is a reason argument of delete_collection: omitted, null, or
// a string.
type reasonCase struct {
	omit  bool
	value any
}

func (r reasonCase) args(args map[string]any) map[string]any {
	if !r.omit {
		args["reason"] = r.value
	}
	return args
}

// deletable is a collection the fixture's user may delete: one of two, as
// the last collection of a workspace cannot be deleted.
func (f *fixture) deletable(t *testing.T) *core.Record {
	t.Helper()
	c := f.collection(t, f.user, map[string]any{})
	f.collection(t, f.user, map[string]any{})
	return c
}

func TestDeleteCollection(t *testing.T) {
	for _, archive := range []bool{false, true} {
		for _, tc := range []struct {
			reason reasonCase
			want   string
		}{
			{reasonCase{omit: true}, ""},
			{reasonCase{value: "  Replaced by a new guide.  "}, "Replaced by a new guide."},
			{reasonCase{value: nil}, ""},
			{reasonCase{value: "   "}, ""},
		} {
			f := setup(t)
			c := f.deletable(t)
			res := f.callTool(t, f.token(t, f.user), "delete_collection", tc.reason.args(map[string]any{"id": c.Id, "archive": archive}))
			if res.isError() || res.object(t)["success"] != true {
				t.Fatalf("archive=%v reason=%+v: %v", archive, tc.reason, res.texts())
			}
			c = f.reload(t, c)
			if c.GetString("deprecatedReason") != tc.want {
				t.Fatalf("reason %q, want %q", c.GetString("deprecatedReason"), tc.want)
			}
			if field := map[bool]string{false: "deletedAt", true: "archivedAt"}[archive]; c.GetDateTime(field).IsZero() {
				t.Fatalf("archive=%v: %s not set", archive, field)
			}
		}

		f := setup(t)
		c := f.deletable(t)
		res := f.callTool(t, f.token(t, f.user), "delete_collection", map[string]any{"id": c.Id, "archive": archive, "reason": strings.Repeat("x", 2001)})
		if !res.isError() {
			t.Fatal("accepted an oversized reason")
		}
		viewer := testutil.User(t, f.app, f.team, "viewer@acme.test", "viewer")
		res = f.callTool(t, f.token(t, viewer), "delete_collection", map[string]any{"id": c.Id, "archive": archive, "reason": "No longer needed"})
		if !res.isError() {
			t.Fatal("a viewer deleted the collection")
		}
		c = f.reload(t, c)
		if c.GetString("deprecatedReason") != "" || !c.GetDateTime("archivedAt").IsZero() || !c.GetDateTime("deletedAt").IsZero() {
			t.Fatalf("collection changed: %v", c.FieldsData())
		}
	}

	// Deleting an archived collection keeps its reason unless one is given.
	for _, tc := range []struct {
		reason reasonCase
		want   string
	}{
		{reasonCase{omit: true}, "Archived reason"},
		{reasonCase{value: nil}, ""},
		{reasonCase{value: "   "}, ""},
	} {
		f := setup(t)
		c := f.deletable(t)
		c.Set("archivedAt", types.NowDateTime())
		c.Set("deprecatedReason", "Archived reason")
		if err := f.app.Save(c); err != nil {
			t.Fatal(err)
		}
		if res := f.callTool(t, f.token(t, f.user), "delete_collection", tc.reason.args(map[string]any{"id": c.Id})); res.isError() {
			t.Fatalf("reason %+v: %v", tc.reason, res.texts())
		}
		c = f.reload(t, c)
		if c.GetDateTime("deletedAt").IsZero() || c.GetString("deprecatedReason") != tc.want {
			t.Fatalf("reason %+v: %v", tc.reason, c.FieldsData())
		}
	}
}

// --- templates --------------------------------------------------------------

func (f *fixture) template(t *testing.T, user *core.Record, collection *core.Record, body string) map[string]any {
	t.Helper()
	req := map[string]any{
		"title": "Template " + nextName(),
		"data": map[string]any{"type": "doc", "content": []any{map[string]any{
			"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": body}},
		}}},
	}
	if collection != nil {
		req["collectionId"] = collection.Id
	}
	return f.as(t, user).Post("/api/templates.create", req).Expect(t, http.StatusOK).Data()
}

func TestListTemplates(t *testing.T) {
	f := setup(t)
	admin := testutil.User(t, f.app, f.team, "boss@acme.test", "admin")
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{"permission": "read_write"})
	workspace := f.template(t, admin, nil, "Workspace body")
	inCollection := f.template(t, f.user, c, "Collection body")

	list := f.callTool(t, token, "list_templates", nil).list(t)
	got := ids(list)
	if !slices.Contains(got, workspace["id"].(string)) || !slices.Contains(got, inCollection["id"].(string)) {
		t.Fatalf("listed %v", got)
	}
	for _, tpl := range list {
		if tpl["id"] == workspace["id"] && (!absolute(tpl["url"]) || tpl["collectionId"] != nil || tpl["text"] != nil) {
			t.Fatalf("template %v", tpl)
		}
	}

	for _, id := range []string{c.Id, c.GetString("urlId")} {
		got = ids(f.callTool(t, token, "list_templates", map[string]any{"collectionId": id}).list(t))
		if len(got) != 1 || got[0] != inCollection["id"] {
			t.Fatalf("collection %s listed %v", id, got)
		}
	}

	// An admin who is not a member of a private collection cannot list its
	// templates, and does not see them in the full list.
	private := f.collection(t, f.user, map[string]any{})
	hidden := f.template(t, f.user, private, "Private body")
	adminToken := f.token(t, admin)
	if res := f.callTool(t, adminToken, "list_templates", map[string]any{"collectionId": private.Id}); !res.isError() {
		t.Fatalf("admin listed a private collection: %v", res.texts())
	}
	if got := ids(f.callTool(t, adminToken, "list_templates", nil).list(t)); slices.Contains(got, hidden["id"].(string)) {
		t.Fatalf("admin listed %v", got)
	}
}

// --- attachments ------------------------------------------------------------

func TestCreateAttachment(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	args := map[string]any{"contentType": "image/png", "name": "test.png", "size": 1000}
	res := f.callTool(t, token, "create_attachment", args)
	if res.isError() {
		t.Fatal(res.texts())
	}
	data := res.object(t)
	attachment, _ := data["attachment"].(map[string]any)
	if !absolute(data["uploadUrl"]) || !absolute(attachment["url"]) ||
		!strings.Contains(attachment["url"].(string), "/api/attachments.redirect?id=") ||
		!strings.Contains(data["curlCommand"].(string), data["uploadUrl"].(string)) {
		t.Fatalf("upload: %v", data)
	}
	rec := f.record(t, "attachments", attachment["id"].(string))
	if rec.GetInt("size") != 1000 || rec.GetString("contentType") != "image/png" ||
		rec.GetString("userId") != f.user.Id || rec.GetString("teamId") != f.team.Id {
		t.Fatalf("attachment %v", rec.FieldsData())
	}

	for _, size := range []any{10_000_000_000, -1, 1.5} {
		if res := f.callTool(t, token, "create_attachment", map[string]any{"contentType": "image/png", "name": "x.png", "size": size}); !res.isError() {
			t.Fatalf("size %v accepted", size)
		}
	}

	res = f.callTool(t, f.token(t, f.user, "read"), "create_attachment", args)
	if res.Error == nil || res.Error.Code != -32602 {
		t.Fatalf("read-only token: %+v", res)
	}
}

// --- comments ---------------------------------------------------------------

func TestListComments(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	doc := f.document(t, f.user, c, "Some anchored words here")
	plain := f.comment(t, f.user, doc, map[string]any{"text": "Plain"})
	anchored := f.comment(t, f.user, doc, map[string]any{"text": "Anchored", "anchorText": "anchored words"})

	list := f.callTool(t, token, "list_comments", map[string]any{"documentId": doc.Id}).list(t)
	got := ids(list)
	if !slices.Contains(got, plain.Id) || !slices.Contains(got, anchored.Id) {
		t.Fatalf("listed %v", got)
	}
	for _, comment := range list {
		if comment["data"] != nil {
			t.Fatalf("comment has data: %v", comment)
		}
		switch comment["id"] {
		case plain.Id:
			if comment["text"] != "Plain" || comment["anchorText"] != nil {
				t.Fatalf("plain comment %v", comment)
			}
		case anchored.Id:
			if comment["anchorText"] != "anchored words" {
				t.Fatalf("anchored comment %v", comment)
			}
		}
	}

	got = ids(f.callTool(t, token, "list_comments", map[string]any{"collectionId": c.GetString("urlId")}).list(t))
	if !slices.Contains(got, plain.Id) {
		t.Fatalf("collection listed %v", got)
	}

	admin := testutil.User(t, f.app, f.team, "boss@acme.test", "admin")
	if res := f.callTool(t, f.token(t, admin), "list_comments", map[string]any{"collectionId": c.Id}); !res.isError() {
		t.Fatal("an admin listed the comments of a private collection")
	}
}

func TestCommentingDisabled(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	doc := f.document(t, f.user, c, "Text")
	comment := f.comment(t, f.user, doc, map[string]any{})
	f.team.Set("preferences", map[string]any{"commenting": false})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}

	for name, args := range map[string]map[string]any{
		"list_comments":  {"documentId": doc.Id},
		"update_comment": {"id": comment.Id, "status": "resolved"},
		"delete_comment": {"id": comment.Id},
	} {
		if res := f.callTool(t, token, name, args); !res.isError() {
			t.Fatalf("%s worked with commenting disabled", name)
		}
	}
	comment = f.reload(t, comment)
	if !comment.GetDateTime("resolvedAt").IsZero() || !comment.GetDateTime("deletedAt").IsZero() {
		t.Fatalf("comment changed: %v", comment.FieldsData())
	}
}

func TestCreateComment(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	doc := f.document(t, f.user, c, "Some anchored words here")

	data := f.callTool(t, token, "create_comment", map[string]any{"documentId": doc.Id, "text": "This is a **test** comment"}).object(t)
	if data["success"] != true || data["documentId"] != doc.Id {
		t.Fatalf("create: %v", data)
	}
	parent := f.record(t, "comments", data["id"].(string))
	if !strings.Contains(parent.GetString("data"), "This is a **test** comment") {
		t.Fatalf("data %s", parent.GetString("data"))
	}

	res := f.callTool(t, token, "create_comment", map[string]any{
		"documentId": doc.GetString("urlId"), "text": "Anchored", "anchorText": "anchored words",
	})
	if res.isError() || res.object(t)["documentId"] != doc.Id {
		t.Fatalf("anchored by urlId: %v", res.texts())
	}

	// Without anchorText, the prefix and suffix are ignored.
	res = f.callTool(t, token, "create_comment", map[string]any{"documentId": doc.Id, "text": "General", "anchorPrefix": "Some"})
	if res.isError() {
		t.Fatalf("prefix without anchorText: %v", res.texts())
	}

	data = f.callTool(t, token, "create_comment", map[string]any{"documentId": doc.Id, "text": "Reply", "parentCommentId": parent.Id}).object(t)
	if reply := f.record(t, "comments", data["id"].(string)); reply.GetString("parentCommentId") != parent.Id {
		t.Fatalf("reply %v", reply.FieldsData())
	}
}

func TestUpdateComment(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	doc := f.document(t, f.user, c, "Text")
	comment := f.comment(t, f.user, doc, map[string]any{"text": "Original"})

	data := f.callTool(t, token, "update_comment", map[string]any{"id": comment.Id, "text": "Updated comment text"}).object(t)
	if data["success"] != true || data["id"] != comment.Id {
		t.Fatalf("update: %v", data)
	}
	if !strings.Contains(f.reload(t, comment).GetString("data"), "Updated comment text") {
		t.Fatal("text not updated")
	}

	for _, args := range []map[string]any{{"id": comment.Id}, {"id": comment.Id, "text": "Updated comment text"}} {
		res := f.callTool(t, token, "update_comment", args)
		if !res.isError() || !strings.Contains(res.texts()[0], "The update resulted in no changes to the comment") {
			t.Fatalf("%v: %v", args, res.texts())
		}
	}

	// Someone who may not read the comment is told so, not that nothing
	// changed.
	outsider := testutil.User(t, f.app, f.team, "outsider@acme.test", "member")
	for _, args := range []map[string]any{{"id": comment.Id}, {"id": comment.Id, "text": "Updated comment text"}} {
		res := f.callTool(t, f.token(t, outsider), "update_comment", args)
		if !res.isError() || strings.Contains(res.texts()[0], "no changes") {
			t.Fatalf("outsider %v: %v", args, res.texts())
		}
	}

	if res := f.callTool(t, token, "update_comment", map[string]any{"id": comment.Id, "status": "resolved"}); res.isError() {
		t.Fatal(res.texts())
	}
	if f.reload(t, comment).GetDateTime("resolvedAt").IsZero() {
		t.Fatal("not resolved")
	}
	if res := f.callTool(t, token, "update_comment", map[string]any{"id": comment.Id, "status": "unresolved"}); res.isError() {
		t.Fatal(res.texts())
	}
	if !f.reload(t, comment).GetDateTime("resolvedAt").IsZero() {
		t.Fatal("still resolved")
	}

	// A refused status change leaves the text as it was, as the Node tool
	// authorizes both before saving either.
	reply := f.comment(t, f.user, doc, map[string]any{"text": "Reply", "parentCommentId": comment.Id})
	before := reply.GetString("data")
	if res := f.callTool(t, token, "update_comment", map[string]any{"id": reply.Id, "text": "Edited reply", "status": "resolved"}); !res.isError() {
		t.Fatal("resolved a reply")
	}
	if f.reload(t, reply).GetString("data") != before {
		t.Fatal("text saved with a refused status change")
	}

	// A key scoped to comments.update only can still tell that nothing
	// changed.
	scoped := f.token(t, f.user, "/api/comments.update")
	if res := f.callTool(t, scoped, "update_comment", map[string]any{"id": strings.ToUpper(comment.Id)}); !res.isError() || !strings.Contains(res.texts()[0], "no changes") {
		t.Fatalf("scoped: %v", res.texts())
	}
}

func TestDeleteComment(t *testing.T) {
	f := setup(t)
	c := f.collection(t, f.user, map[string]any{"permission": "read_write"})
	doc := f.document(t, f.user, c, "Text")
	comment := f.comment(t, f.user, doc, map[string]any{})

	other := testutil.User(t, f.app, f.team, "other@acme.test", "member")
	if res := f.callTool(t, f.token(t, other), "delete_comment", map[string]any{"id": comment.Id}); !res.isError() {
		t.Fatal("someone else deleted the comment")
	}
	if data := f.callTool(t, f.token(t, f.user), "delete_comment", map[string]any{"id": comment.Id}).object(t); data["success"] != true {
		t.Fatalf("delete: %v", data)
	}
	if f.reload(t, comment).GetDateTime("deletedAt").IsZero() {
		t.Fatal("not deleted")
	}
}

// --- fetch ------------------------------------------------------------------

func TestFetchCollection(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	doc := f.document(t, f.user, c, "Text")

	res := f.callTool(t, token, "fetch", map[string]any{"resource": "collection", "id": c.Id})
	texts := res.texts()
	if len(texts) != 2 || !strings.Contains(texts[1], doc.Id) {
		t.Fatalf("member: %v", texts)
	}
	if data := res.object(t); data["id"] != c.Id || !absolute(data["url"]) || data["shareUrl"] != nil {
		t.Fatalf("collection %v", data)
	}

	// An admin who is not a member reads the metadata, not the tree.
	admin := testutil.User(t, f.app, f.team, "boss@acme.test", "admin")
	texts = f.callTool(t, f.token(t, admin), "fetch", map[string]any{"resource": "collection", "id": c.Id}).texts()
	if len(texts) != 1 || strings.Contains(strings.Join(texts, ""), doc.Id) {
		t.Fatalf("admin: %v", texts)
	}

	// A key scoped to collections.info gets the tree too.
	texts = f.callTool(t, f.token(t, f.user, "/api/collections.info"), "fetch", map[string]any{"resource": "collection", "id": c.Id}).texts()
	if len(texts) != 2 || !strings.Contains(texts[1], doc.Id) {
		t.Fatalf("scoped: %v", texts)
	}

	share := testutil.Save(t, f.app, "shares", map[string]any{
		"teamId": f.team.Id, "userId": f.user.Id, "outlineCollectionId": c.Id, "published": true,
	})
	data := f.callTool(t, token, "fetch", map[string]any{"resource": "collection", "id": c.Id}).object(t)
	if u, _ := data["shareUrl"].(string); !absolute(u) || !strings.Contains(u, "/s/"+share.Id) {
		t.Fatalf("shareUrl %v", data["shareUrl"])
	}
}

func TestFetchDocument(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{"name": "Engineering"})
	doc := f.document(t, f.user, c, "Hello")

	res := f.callTool(t, token, "fetch", map[string]any{"resource": "document", "id": doc.Id})
	texts := res.texts()
	if len(texts) != 2 || !strings.Contains(texts[1], "Hello") {
		t.Fatalf("texts %v", texts)
	}
	metadata := res.object(t)
	document, _ := metadata["document"].(map[string]any)
	if document["id"] != doc.Id || document["title"] != doc.GetString("title") || !absolute(document["url"]) ||
		document["text"] != nil || document["commentCount"] != 0.0 ||
		metadata["textLength"] != nil || metadata["nextOffset"] != nil || metadata["breadcrumb"] != "Engineering" ||
		metadata["shareUrl"] != nil {
		t.Fatalf("metadata %v", metadata)
	}

	share := testutil.Save(t, f.app, "shares", map[string]any{
		"teamId": f.team.Id, "userId": f.user.Id, "documentId": doc.Id, "published": true,
	})
	thread := f.comment(t, f.user, doc, map[string]any{})
	f.comment(t, f.user, doc, map[string]any{"parentCommentId": thread.Id})
	resolved := f.comment(t, f.user, doc, map[string]any{})
	f.as(t, f.user).Post("/api/comments.resolve", map[string]any{"id": resolved.Id}).Expect(t, http.StatusOK)

	metadata = f.callTool(t, token, "fetch", map[string]any{"resource": "document", "id": doc.Id}).object(t)
	if u, _ := metadata["shareUrl"].(string); !strings.HasSuffix(u, "/s/"+share.Id) || !absolute(u) {
		t.Fatalf("shareUrl %v", metadata["shareUrl"])
	}
	if got := metadata["document"].(map[string]any)["commentCount"]; got != 2.0 {
		t.Fatalf("commentCount %v", got)
	}

	share.Set("revokedAt", types.NowDateTime())
	if err := f.app.Save(share); err != nil {
		t.Fatal(err)
	}
	if metadata = f.callTool(t, token, "fetch", map[string]any{"resource": "document", "id": doc.Id}).object(t); metadata["shareUrl"] != nil {
		t.Fatalf("revoked share: %v", metadata["shareUrl"])
	}

	// A deleted document is not found, even by who could restore it.
	f.as(t, f.user).Post("/api/documents.delete", map[string]any{"id": doc.Id}).Expect(t, http.StatusOK)
	if res := f.callTool(t, token, "fetch", map[string]any{"resource": "document", "id": doc.Id}); !res.isError() {
		t.Fatalf("deleted document: %v", res.texts())
	}
}

func TestFetchPaging(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	c := f.collection(t, f.user, map[string]any{})
	fetch := func(doc *core.Record, offset, limit int) (string, map[string]any) {
		res := f.callTool(t, token, "fetch", map[string]any{"resource": "document", "id": doc.Id, "offset": offset, "limit": limit})
		return res.texts()[1], res.object(t)
	}

	lines := make([]string, 50)
	for i := range lines {
		lines[i] = "Line " + string(rune('A'+i%26)) + strings.Repeat("!", i/26)
	}
	doc := f.document(t, f.user, c, strings.Join(lines, "\n\n"))
	offset, pages, combined, length := 0, 0, "", 0
	for {
		text, metadata := fetch(doc, offset, 100)
		if len([]rune(text)) > 100 {
			t.Fatalf("page of %d characters", len(text))
		}
		combined += text
		pages++
		next, ok := metadata["nextOffset"].(float64)
		if !ok {
			break
		}
		if !strings.HasSuffix(text, "\n") {
			t.Fatalf("page %q does not end a line", text)
		}
		length = int(metadata["textLength"].(float64))
		offset = int(next)
	}
	if pages < 2 || len(combined) != length || !strings.Contains(combined, lines[0]) || !strings.Contains(combined, lines[49]) {
		t.Fatalf("%d pages, %d of %d characters", pages, len(combined), length)
	}

	long := f.document(t, f.user, c, strings.Repeat("a", 250))
	if text, metadata := fetch(long, 0, 100); text != strings.Repeat("a", 100) || metadata["nextOffset"] != 100.0 {
		t.Fatalf("long line: %q %v", text, metadata)
	}

	emoji := f.document(t, f.user, c, strings.Repeat("a", 99)+"😀b")
	if text, metadata := fetch(emoji, 0, 100); text != strings.Repeat("a", 99)+"😀" || metadata["nextOffset"] != 101.0 {
		t.Fatalf("first page: %q %v", text, metadata)
	}
	if text, metadata := fetch(emoji, 99, 1); text != "😀" || metadata["nextOffset"] != 101.0 {
		t.Fatalf("second page: %q %v", text, metadata)
	}
}

func TestFetchOthers(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)

	admin := testutil.User(t, f.app, f.team, "boss@acme.test", "admin")
	tpl := f.template(t, admin, nil, "Body of the template")
	res := f.callTool(t, token, "fetch", map[string]any{"resource": "template", "id": tpl["id"]})
	if res.isError() || len(res.texts()) != 2 || !strings.Contains(res.texts()[1], "Body of the template") {
		t.Fatalf("template: %v", res.texts())
	}
	if data := res.object(t); data["id"] != tpl["id"] || !absolute(data["url"]) {
		t.Fatalf("template %v", data)
	}

	for _, id := range []string{"current_user", "ME", f.user.Id} {
		if data := f.callTool(t, token, "fetch", map[string]any{"resource": "user", "id": id}).object(t); data["id"] != f.user.Id {
			t.Fatalf("user %s: %v", id, data)
		}
	}

	upload := f.callTool(t, token, "create_attachment", map[string]any{"contentType": "image/png", "name": "test.png", "size": 10}).object(t)
	attachment := upload["attachment"].(map[string]any)
	for _, id := range []any{attachment["id"], attachment["url"]} {
		data := f.callTool(t, token, "fetch", map[string]any{"resource": "attachment", "id": id}).object(t)
		if data["id"] != attachment["id"] || data["name"] != "test.png" || data["size"] != 10.0 ||
			!strings.HasPrefix(data["signedUrl"].(string), appURL+"/api/files.get?sig=") {
			t.Fatalf("attachment %v", data)
		}
	}
	otherTeam := testutil.Team(t, f.app, "Other")
	stranger := testutil.User(t, f.app, otherTeam, "stranger@other.test", "admin")
	if res := f.callTool(t, f.token(t, stranger), "fetch", map[string]any{"resource": "attachment", "id": attachment["id"]}); !res.isError() {
		t.Fatal("another workspace read the attachment")
	}
}
