package comments_test

// These tests mirror server/routes/api/comments/comments.test.ts and
// reactions/reactions.test.ts. The content checks that need the editor
// schema (markdown parsing, comment schema validation, anchoring by text
// and node hash) are covered with the real editor in
// server/sidecar/comments.test.ts; here the content.Stub stands in.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/comments"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app     core.App
	stub    *content.Stub
	handler http.Handler
	team    *core.Record
	admin   *core.Record
	member  *core.Record
	other   *core.Record
	viewer  *core.Record
	open    *core.Record
	doc     *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}}.WithDefaults(app)

	// Registered as in main.go.
	repo.RegisterHooks(app, deps.Events)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited, comments.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	comments.Register(app, deps)

	f := &fixture{app: app, stub: stub}
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.other = testutil.User(t, app, f.team, "other@acme.test", "member")
	f.viewer = testutil.User(t, app, f.team, "viewer@acme.test", "viewer")
	f.handler = testutil.Handler(t, app)

	open := f.as(t, f.admin).Post("/api/collections.create", map[string]any{"name": "Open", "permission": "read_write"}).Expect(t, http.StatusOK).Data()
	f.open = f.find(t, "collections", open["id"].(string))
	f.doc = f.document(t, f.open, nil)
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

func (f *fixture) find(t *testing.T, collection, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

var urlIDs = 0

// document creates a published document in c by the member.
func (f *fixture) document(t *testing.T, c *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	urlIDs++
	data := map[string]any{
		"title":               "Doc",
		"urlId":               fmt.Sprintf("cmt%07d", urlIDs),
		"teamId":              f.team.Id,
		"createdById":         f.member.Id,
		"lastModifiedById":    f.member.Id,
		"publishedAt":         types.NowDateTime(),
		"content":             content.EmptyDoc,
		"outlineCollectionId": c.Id,
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "documents", data)
}

// paragraph is comment data with one paragraph of text.
func paragraph(text string) map[string]any {
	return map[string]any{"type": "doc", "content": []any{map[string]any{
		"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}},
	}}}
}

// comment creates a comment by user on doc, with extra columns.
func (f *fixture) comment(t *testing.T, user, doc *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"data": paragraph("test"), "createdById": user.Id, "documentId": doc.Id}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "comments", data)
}

func (f *fixture) resolved(t *testing.T, user, doc *core.Record) *core.Record {
	return f.comment(t, user, doc, map[string]any{"resolvedAt": types.NowDateTime(), "resolvedById": user.Id})
}

// setCreatedAt moves a comment's createdAt, which PocketBase sets on save.
func (f *fixture) setCreatedAt(t *testing.T, c *core.Record, at time.Time) {
	t.Helper()
	dt, _ := types.ParseDateTime(at)
	if _, err := f.app.DB().Update("comments", dbx.Params{"createdAt": dt.String()}, dbx.HashExp{"id": c.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
}

func abilities(t *testing.T, res testutil.Response) map[string]any {
	t.Helper()
	policies, _ := res.JSON["policies"].([]any)
	if len(policies) != 1 {
		t.Fatalf("expected one policy, got %v", res.JSON["policies"])
	}
	return policies[0].(map[string]any)["abilities"].(map[string]any)
}

func ids(items []map[string]any) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it["id"].(string)
	}
	return out
}

func jsonEqual(t *testing.T, got, want any) bool {
	t.Helper()
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	var x, y any
	_ = json.Unmarshal(a, &x)
	_ = json.Unmarshal(b, &y)
	a, _ = json.Marshal(x)
	b, _ = json.Marshal(y)
	return string(a) == string(b)
}

func TestRequiresAuthentication(t *testing.T) {
	f := setup(t)
	for _, route := range []string{
		"comments.info", "comments.list", "comments.create", "comments.update", "comments.delete",
		"comments.resolve", "comments.unresolve", "comments.add_reaction", "comments.remove_reaction", "reactions.list",
	} {
		rec := testutil.NewClient(t, f.app, f.handler, f.member)
		rec.Header.Set("Authorization", "Bearer invalid")
		rec.Post("/api/"+route, nil).Expect(t, http.StatusUnauthorized)
	}
}

func TestInfo(t *testing.T) {
	f := setup(t)
	c := f.comment(t, f.other, f.doc, nil)

	res := f.as(t, f.member).Post("/api/comments.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
	if res.Data()["id"] != c.Id || !jsonEqual(t, res.Data()["data"], paragraph("test")) {
		t.Fatalf("unexpected comment %v", res.Data())
	}
	if res.Data()["createdBy"].(map[string]any)["id"] != f.other.Id || res.Data()["anchorText"] != nil {
		t.Fatalf("unexpected author or anchor %v", res.Data())
	}
	a := abilities(t, res)
	if a["read"] != true || a["update"] != false || a["delete"] != false {
		t.Fatalf("member abilities %v", a)
	}

	// Admins may update and delete any comment.
	a = abilities(t, f.as(t, f.admin).Post("/api/comments.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK))
	if a["read"] != true || a["update"] != true || a["delete"] != true {
		t.Fatalf("admin abilities %v", a)
	}

	f.as(t, f.member).Post("/api/comments.info", map[string]any{"id": "0b4f1c1e-0000-4000-8000-000000000009"}).Expect(t, http.StatusNotFound)
}

func TestInfoAnchorText(t *testing.T) {
	f := setup(t)
	anchored := f.comment(t, f.member, f.doc, nil)
	other := f.comment(t, f.member, f.doc, nil)
	f.doc.Set("content", map[string]any{"type": "doc", "content": []any{map[string]any{
		"type": "paragraph", "content": []any{map[string]any{
			"type": "text", "text": "anchor text",
			"marks": []any{map[string]any{"type": "comment", "attrs": map[string]any{"id": anchored.Id, "userId": f.member.Id}}},
		}},
	}}})
	if err := f.app.Save(f.doc); err != nil {
		t.Fatal(err)
	}

	member := f.as(t, f.member)
	res := member.Post("/api/comments.info", map[string]any{"id": anchored.Id, "includeAnchorText": true}).Expect(t, http.StatusOK)
	if res.Data()["anchorText"] != "anchor text" {
		t.Fatalf("expected the anchor text, got %v", res.Data()["anchorText"])
	}
	res = member.Post("/api/comments.info", map[string]any{"id": other.Id, "includeAnchorText": true}).Expect(t, http.StatusOK)
	if _, ok := res.Data()["anchorText"]; ok {
		t.Fatalf("expected no anchor text, got %v", res.Data()["anchorText"])
	}

	// The list includes them per comment.
	res = member.Post("/api/comments.list", map[string]any{"documentId": f.doc.Id, "includeAnchorText": true, "sort": "createdAt", "direction": "ASC"}).Expect(t, http.StatusOK)
	list := res.List()
	if len(list) != 2 || list[0]["anchorText"] != "anchor text" || list[1]["anchorText"] != nil {
		t.Fatalf("unexpected list %v", list)
	}
}

func TestList(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	first := f.comment(t, f.member, f.doc, nil)
	f.setCreatedAt(t, first, time.Now().Add(-time.Second))
	resolved := f.resolved(t, f.member, f.doc)

	// All comments of a document, newest first.
	res := member.Post("/api/comments.list", map[string]any{"documentId": f.doc.Id}).Expect(t, http.StatusOK)
	if got := ids(res.List()); !slices.Equal(got, []string{resolved.Id, first.Id}) {
		t.Fatalf("expected newest first, got %v", got)
	}
	if res.JSON["pagination"].(map[string]any)["total"] != float64(2) || len(res.JSON["policies"].([]any)) != 2 {
		t.Fatalf("unexpected pagination or policies %v", res.JSON)
	}

	// statusFilter
	res = member.Post("/api/comments.list", map[string]any{"documentId": f.doc.Id, "statusFilter": []string{"resolved"}}).Expect(t, http.StatusOK)
	if got := ids(res.List()); !slices.Equal(got, []string{resolved.Id}) {
		t.Fatalf("expected the resolved comment, got %v", got)
	}
	a := abilities(t, res)
	if a["unresolve"] != true || a["resolve"] != false {
		t.Fatalf("resolved abilities %v", a)
	}

	// parentCommentId
	reply := f.comment(t, f.member, f.doc, map[string]any{"parentCommentId": first.Id})
	res = member.Post("/api/comments.list", map[string]any{"parentCommentId": first.Id}).Expect(t, http.StatusOK)
	if got := ids(res.List()); !slices.Equal(got, []string{reply.Id}) {
		t.Fatalf("expected the reply, got %v", got)
	}

	// A collection's comments, and every comment the actor can read.
	other := f.as(t, f.admin).Post("/api/collections.create", map[string]any{"name": "Other", "permission": "read_write"}).Expect(t, http.StatusOK).Data()
	otherDoc := f.document(t, f.find(t, "collections", other["id"].(string)), nil)
	elsewhere := f.comment(t, f.member, otherDoc, nil)
	res = member.Post("/api/comments.list", map[string]any{"collectionId": other["id"]}).Expect(t, http.StatusOK)
	if got := ids(res.List()); !slices.Equal(got, []string{elsewhere.Id}) {
		t.Fatalf("expected the collection's comment, got %v", got)
	}
	res = member.Post("/api/comments.list", nil).Expect(t, http.StatusOK)
	if got := ids(res.List()); len(got) != 4 || res.JSON["pagination"].(map[string]any)["total"] != float64(4) {
		t.Fatalf("expected every comment, got %v", got)
	}

	// Drafts and deleted documents are left out.
	draft := f.document(t, f.open, map[string]any{"publishedAt": ""})
	f.comment(t, f.member, draft, nil)
	deleted := f.document(t, f.open, map[string]any{"deletedAt": types.NowDateTime()})
	f.comment(t, f.member, deleted, nil)
	res = member.Post("/api/comments.list", nil).Expect(t, http.StatusOK)
	if got := ids(res.List()); len(got) != 4 {
		t.Fatalf("expected drafts and deleted documents left out, got %v", got)
	}

	member.Post("/api/comments.list", map[string]any{"sort": "title"}).Expect(t, http.StatusBadRequest)
	member.Post("/api/comments.list", map[string]any{"statusFilter": []string{"open"}}).Expect(t, http.StatusBadRequest)
}

func TestListPrivateCollection(t *testing.T) {
	f := setup(t)
	private := f.as(t, f.member).Post("/api/collections.create", map[string]any{"name": "Private"}).Expect(t, http.StatusOK).Data()
	doc := f.document(t, f.find(t, "collections", private["id"].(string)), nil)
	f.comment(t, f.member, doc, nil)

	// An admin who is not a member of a private collection cannot list it.
	f.as(t, f.admin).Post("/api/comments.list", map[string]any{"collectionId": private["id"]}).Expect(t, http.StatusForbidden)
	res := f.as(t, f.admin).Post("/api/comments.list", nil).Expect(t, http.StatusOK)
	if len(res.List()) != 0 {
		t.Fatalf("expected no comments, got %v", res.List())
	}
}

func TestListReactionSummary(t *testing.T) {
	f := setup(t)
	reactions := []any{
		map[string]any{"emoji": "😄", "userIds": []any{f.member.Id}},
		map[string]any{"emoji": "🙃", "userIds": []any{f.member.Id}},
	}
	f.comment(t, f.member, f.doc, map[string]any{"reactions": reactions})
	res := f.as(t, f.member).Post("/api/comments.list", map[string]any{"documentId": f.doc.Id}).Expect(t, http.StatusOK)
	if !jsonEqual(t, res.List()[0]["reactions"], reactions) {
		t.Fatalf("unexpected reactions %v", res.List()[0]["reactions"])
	}
}

func TestCommentingDisabled(t *testing.T) {
	f := setup(t)
	f.team.Set("preferences", map[string]any{"commenting": "none"})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	c := f.comment(t, f.member, f.doc, nil)
	res := f.as(t, f.member).Post("/api/comments.list", nil).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "Commenting is currently disabled" {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}

	// reactions.list has no middleware, the policy refuses.
	f.as(t, f.member).Post("/api/reactions.list", map[string]any{"commentId": c.Id}).Expect(t, http.StatusForbidden)
}

func TestCreate(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	res := member.Post("/api/comments.create", map[string]any{"documentId": f.doc.Id, "data": paragraph("Hello")}).Expect(t, http.StatusOK)
	if !jsonEqual(t, res.Data()["data"], paragraph("Hello")) || res.Data()["createdById"] != f.member.Id {
		t.Fatalf("unexpected comment %v", res.Data())
	}
	a := abilities(t, res)
	if a["read"] != true || a["update"] != true || a["delete"] != true {
		t.Fatalf("author abilities %v", a)
	}
	var count int
	_ = f.app.DB().Select("count(*)").From("events").Where(dbx.HashExp{"name": "comments.create", "modelId": res.Data()["id"]}).Row(&count)
	if count != 1 {
		t.Fatalf("expected a comments.create event, got %d", count)
	}

	// From markdown text.
	res = member.Post("/api/comments.create", map[string]any{"documentId": f.doc.Id, "text": "test"}).Expect(t, http.StatusOK)
	if !jsonEqual(t, res.Data()["data"], paragraph("test")) {
		t.Fatalf("unexpected data %v", res.Data()["data"])
	}

	// With a given id.
	id := "0b4f1c1e-0000-4000-8000-0000000000aa"
	res = member.Post("/api/comments.create", map[string]any{"id": id, "documentId": f.doc.Id, "text": "x"}).Expect(t, http.StatusOK)
	if res.Data()["id"] != id {
		t.Fatalf("expected id %s, got %v", id, res.Data()["id"])
	}

	// Data that is empty, only whitespace, invalid or not in the comment
	// schema is refused, as are requests with neither data nor text.
	heading := map[string]any{"type": "doc", "content": []any{map[string]any{
		"type": "heading", "attrs": map[string]any{"level": 1}, "content": []any{map[string]any{"type": "text", "text": "Heading"}},
	}}}
	for _, data := range []any{nil, map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph"}}}, paragraph("  \n\r\n"), map[string]any{"type": "nonsense"}, heading} {
		member.Post("/api/comments.create", map[string]any{"documentId": f.doc.Id, "data": data}).Expect(t, http.StatusBadRequest)
	}
	member.Post("/api/comments.create", map[string]any{"documentId": f.doc.Id}).Expect(t, http.StatusBadRequest)

	// Images, lists and mentions are allowed.
	allowed := []any{
		map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{
			map[string]any{"type": "image", "attrs": map[string]any{"src": "https://example.com/image.png", "alt": "Example image"}},
		}}}},
		map[string]any{"type": "doc", "content": []any{map[string]any{"type": "bullet_list", "content": []any{
			map[string]any{"type": "list_item", "content": []any{paragraph("Item 1")["content"].([]any)[0]}},
		}}}},
		map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{
			map[string]any{"type": "text", "text": "Hello "},
			map[string]any{"type": "mention", "attrs": map[string]any{"type": "user", "label": "Other", "modelId": f.other.Id, "id": f.other.Id}},
		}}}},
	}
	for _, data := range allowed {
		res := member.Post("/api/comments.create", map[string]any{"documentId": f.doc.Id, "data": data}).Expect(t, http.StatusOK)
		if !jsonEqual(t, res.Data()["data"], data) {
			t.Fatalf("expected %v, got %v", data, res.Data()["data"])
		}
	}

	// Commenting needs the comment ability on the document.
	private := f.as(t, f.member).Post("/api/collections.create", map[string]any{"name": "Private"}).Expect(t, http.StatusOK).Data()
	hidden := f.document(t, f.find(t, "collections", private["id"].(string)), nil)
	f.as(t, f.other).Post("/api/comments.create", map[string]any{"documentId": hidden.Id, "text": "x"}).Expect(t, http.StatusForbidden)
}

func TestCreateReply(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	thread := f.comment(t, f.member, f.doc, nil)
	reply := f.comment(t, f.member, f.doc, map[string]any{"parentCommentId": thread.Id})

	res := member.Post("/api/comments.create", map[string]any{"documentId": f.doc.Id, "parentCommentId": reply.Id, "text": "x"}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "Cannot reply to a reply" {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}
	other := f.document(t, f.open, nil)
	res = member.Post("/api/comments.create", map[string]any{"documentId": other.Id, "parentCommentId": thread.Id, "text": "x"}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "Parent comment must belong to the same document" {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}

	// A reply on a resolved thread is created resolved.
	resolved := f.resolved(t, f.admin, f.doc)
	res = member.Post("/api/comments.create", map[string]any{"documentId": f.doc.Id, "parentCommentId": resolved.Id, "text": "x"}).Expect(t, http.StatusOK)
	if res.Data()["resolvedById"] != f.admin.Id || res.Data()["resolvedAt"] == nil {
		t.Fatalf("expected the reply resolved, got %v", res.Data())
	}
}

// imageDocument is the anchoring tests' document: text and an image.
func imageDocument() map[string]any {
	return map[string]any{"type": "doc", "content": []any{
		paragraph("The quick brown fox")["content"].([]any)[0],
		map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "image", "attrs": map[string]any{"src": "https://example.com/a.png"}}}},
	}}
}

func TestCreateAnchored(t *testing.T) {
	f := setup(t)
	doc := f.document(t, f.open, map[string]any{"content": imageDocument()})
	if doc.GetString("state") != "" {
		t.Fatal("expected a document without state")
	}
	updatedAt := doc.GetString("updatedAt")
	revisions := doc.GetInt("revisionCount")

	// A viewer can anchor a comment to text. The document gets state, and
	// its updatedAt is left alone.
	res := f.as(t, f.viewer).Post("/api/comments.create", map[string]any{"documentId": doc.Id, "text": "viewer comment", "anchorText": "brown fox"}).Expect(t, http.StatusOK)
	id := res.Data()["id"].(string)
	doc = f.find(t, "documents", doc.Id)
	if doc.GetString("state") == "" || doc.GetString("updatedAt") != updatedAt || doc.GetInt("revisionCount") != revisions+1 {
		t.Fatalf("unexpected document after anchoring: state %q, updatedAt %s (was %s)", doc.GetString("state"), doc.GetString("updatedAt"), updatedAt)
	}
	marks, _ := f.stub.CommentMarks(t.Context(), content.DocumentSource{State: doc.GetString("state")})
	if len(marks) != 1 || marks[0].ID != id || marks[0].UserID != f.viewer.Id || marks[0].Text != "brown fox" {
		t.Fatalf("unexpected marks %v", marks)
	}
	if !slices.Contains(f.stub.Reloaded, doc.Id) {
		t.Fatalf("expected editors reloaded, got %v", f.stub.Reloaded)
	}

	// A node, which the stub finds by its src.
	res = f.as(t, f.member).Post("/api/comments.create", map[string]any{"documentId": doc.Id, "text": "on image", "anchorNodeId": "https://example.com/a.png"}).Expect(t, http.StatusOK)
	var data map[string]any
	_ = json.Unmarshal([]byte(f.find(t, "documents", doc.Id).GetString("content")), &data)
	image := data["content"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	want := []any{map[string]any{"type": "comment", "attrs": map[string]any{"id": res.Data()["id"], "userId": f.member.Id, "draft": false, "resolved": false}}}
	if !jsonEqual(t, image["attrs"].(map[string]any)["marks"], want) {
		t.Fatalf("unexpected image marks %v", image["attrs"])
	}

	member := f.as(t, f.member)
	member.Post("/api/comments.create", map[string]any{"documentId": doc.Id, "text": "x", "anchorText": "brown fox", "anchorNodeId": "x"}).Expect(t, http.StatusBadRequest)
	member.Post("/api/comments.create", map[string]any{"documentId": doc.Id, "text": "x", "anchorPrefix": "The"}).Expect(t, http.StatusBadRequest)
	res = member.Post("/api/comments.create", map[string]any{"documentId": doc.Id, "text": "x", "anchorNodeId": "unknown-hash"}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "anchorNodeId was not found in the document" {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}

	// A failed anchor creates no comment.
	var count int
	_ = f.app.DB().Select("count(*)").From("comments").Row(&count)
	if count != 2 {
		t.Fatalf("expected two comments, got %d", count)
	}
}

func TestUpdate(t *testing.T) {
	f := setup(t)
	c := f.comment(t, f.member, f.doc, nil)
	member := f.as(t, f.member)

	res := member.Post("/api/comments.update", map[string]any{"id": c.Id, "data": paragraph("test")}).Expect(t, http.StatusOK)
	a := abilities(t, res)
	if !jsonEqual(t, res.Data()["data"], paragraph("test")) || a["update"] != true || a["delete"] != true {
		t.Fatalf("unexpected update %v %v", res.Data(), a)
	}
	res = member.Post("/api/comments.update", map[string]any{"id": c.Id, "text": "Updated text"}).Expect(t, http.StatusOK)
	if !jsonEqual(t, res.Data()["data"], paragraph("Updated text")) {
		t.Fatalf("unexpected data %v", res.Data()["data"])
	}
	heading := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "heading", "content": []any{map[string]any{"type": "text", "text": "Heading"}}}}}
	member.Post("/api/comments.update", map[string]any{"id": c.Id, "data": heading}).Expect(t, http.StatusBadRequest)
	member.Post("/api/comments.update", map[string]any{"id": c.Id}).Expect(t, http.StatusBadRequest)

	// Only the author or an admin can update.
	f.as(t, f.other).Post("/api/comments.update", map[string]any{"id": c.Id, "text": "x"}).Expect(t, http.StatusForbidden)
	f.as(t, f.admin).Post("/api/comments.update", map[string]any{"id": c.Id, "text": "by admin"}).Expect(t, http.StatusOK)

	// The event carries the mentions that are new.
	mention := func(id, kind string) map[string]any {
		return map[string]any{"type": "mention", "attrs": map[string]any{"type": kind, "id": id, "modelId": id, "label": id}}
	}
	withMentions := func(ms ...any) map[string]any {
		return map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": ms}}}
	}
	member.Post("/api/comments.update", map[string]any{"id": c.Id, "data": withMentions(mention("u1", "user"))}).Expect(t, http.StatusOK)
	member.Post("/api/comments.update", map[string]any{"id": c.Id, "data": withMentions(mention("u1", "user"), mention("u2", "user"), mention("g1", "group"))}).Expect(t, http.StatusOK)
	var data []string
	err := f.app.DB().Select("data").From("events").
		Where(dbx.HashExp{"name": "comments.update", "modelId": c.Id}).OrderBy("rowid DESC").Limit(1).Column(&data)
	if err != nil || len(data) != 1 {
		t.Fatalf("expected an event: %v", err)
	}
	var got struct {
		NewMentionIDs []string `json:"newMentionIds"`
	}
	_ = json.Unmarshal([]byte(data[0]), &got)
	if !slices.Equal(got.NewMentionIDs, []string{"u2", "g1"}) {
		t.Fatalf("unexpected newMentionIds %s", data[0])
	}
}

func TestResolve(t *testing.T) {
	f := setup(t)
	c := f.comment(t, f.member, f.doc, nil)
	reply := f.comment(t, f.member, f.doc, map[string]any{"parentCommentId": c.Id})
	member := f.as(t, f.member)

	res := member.Post("/api/comments.resolve", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
	d := res.Data()
	updatedAt := c.GetDateTime("updatedAt").Time().UTC().Format("2006-01-02T15:04:05.000Z")
	if d["updatedAt"] != updatedAt || d["resolvedAt"] == nil || d["resolvedById"] != f.member.Id || d["resolvedBy"].(map[string]any)["id"] != f.member.Id {
		t.Fatalf("unexpected resolved comment %v", d)
	}
	a := abilities(t, res)
	if a["read"] != true || a["update"] != true || a["delete"] != true || a["unresolve"] != true || a["resolve"] != false {
		t.Fatalf("resolved abilities %v", a)
	}
	if got := f.find(t, "comments", reply.Id); got.GetString("resolvedById") != f.member.Id || got.GetString("resolvedAt") != f.find(t, "comments", c.Id).GetString("resolvedAt") {
		t.Fatalf("expected the reply resolved with its thread, got %v", got)
	}

	// Replies cannot be resolved, and a resolved thread not again.
	member.Post("/api/comments.resolve", map[string]any{"id": reply.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/comments.resolve", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)

	res = member.Post("/api/comments.unresolve", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
	d = res.Data()
	if d["updatedAt"] != updatedAt || d["resolvedAt"] != nil || d["resolvedBy"] != nil || d["resolvedById"] != nil {
		t.Fatalf("unexpected unresolved comment %v", d)
	}
	a = abilities(t, res)
	if a["resolve"] != true || a["unresolve"] != false {
		t.Fatalf("unresolved abilities %v", a)
	}
	if got := f.find(t, "comments", reply.Id); got.GetString("resolvedById") != "" || got.GetString("resolvedAt") != "" {
		t.Fatalf("expected the reply unresolved, got %v", got)
	}

	// Resolving needs update on the document: viewers cannot.
	f.as(t, f.viewer).Post("/api/comments.resolve", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
}

func TestDelete(t *testing.T) {
	f := setup(t)
	c := f.comment(t, f.member, f.doc, nil)
	reply := f.comment(t, f.other, f.doc, map[string]any{"parentCommentId": c.Id})

	f.as(t, f.other).Post("/api/comments.delete", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	res := f.as(t, f.member).Post("/api/comments.delete", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
	if res.JSON["success"] != true {
		t.Fatalf("unexpected response %v", res.JSON)
	}

	// Comments are paranoid: both stay, deleted, with the thread.
	if f.find(t, "comments", c.Id).GetString("deletedAt") == "" || f.find(t, "comments", reply.Id).GetString("deletedAt") == "" {
		t.Fatal("expected the comment and its reply deleted")
	}
	f.as(t, f.member).Post("/api/comments.info", map[string]any{"id": c.Id}).Expect(t, http.StatusNotFound)
	var count int
	_ = f.app.DB().Select("count(*)").From("events").Where(dbx.HashExp{"name": "comments.delete", "modelId": c.Id}).Row(&count)
	if count != 1 {
		t.Fatalf("expected a comments.delete event, got %d", count)
	}
}

func (f *fixture) summary(t *testing.T, c *core.Record) []any {
	t.Helper()
	var out []any
	_ = f.find(t, "comments", c.Id).UnmarshalJSONField("reactions", &out)
	return out
}

func (f *fixture) reactions(t *testing.T, c *core.Record) int {
	var n int
	_ = f.app.DB().Select("count(*)").From("reactions").Where(dbx.HashExp{"commentId": c.Id}).Row(&n)
	return n
}

func TestAddReaction(t *testing.T) {
	f := setup(t)
	c := f.comment(t, f.member, f.doc, nil)
	member := f.as(t, f.member)

	res := member.Post("/api/comments.add_reaction", map[string]any{"id": c.Id, "emoji": "😄"}).Expect(t, http.StatusOK)
	if res.JSON["success"] != true || f.reactions(t, c) != 1 {
		t.Fatalf("expected a reaction, got %v", res.JSON)
	}
	if want := []any{map[string]any{"emoji": "😄", "userIds": []any{f.member.Id}}}; !jsonEqual(t, f.summary(t, c), want) {
		t.Fatalf("unexpected summary %v", f.summary(t, c))
	}

	// Existing reactions are kept.
	existing := f.comment(t, f.member, f.doc, map[string]any{"reactions": []any{map[string]any{"emoji": "😄", "userIds": []any{"test-user"}}}})
	member.Post("/api/comments.add_reaction", map[string]any{"id": existing.Id, "emoji": "😄"}).Expect(t, http.StatusOK)
	if want := []any{map[string]any{"emoji": "😄", "userIds": []any{"test-user", f.member.Id}}}; !jsonEqual(t, f.summary(t, existing), want) {
		t.Fatalf("unexpected summary %v", f.summary(t, existing))
	}

	// Custom emojis of the workspace only.
	attachment := func(team, user *core.Record) string {
		return testutil.Save(t, f.app, "attachments", map[string]any{"teamId": team.Id, "userId": user.Id, "key": "uploads/" + user.Id}).Id
	}
	emoji := testutil.Save(t, f.app, "emojis", map[string]any{"name": "party", "teamId": f.team.Id, "createdById": f.member.Id, "attachmentId": attachment(f.team, f.member)})
	member.Post("/api/comments.add_reaction", map[string]any{"id": c.Id, "emoji": emoji.Id}).Expect(t, http.StatusOK)
	if got := f.summary(t, c); len(got) != 2 || got[1].(map[string]any)["emoji"] != emoji.Id {
		t.Fatalf("unexpected summary %v", got)
	}
	otherTeam := testutil.Team(t, f.app, "Other")
	stranger := testutil.User(t, f.app, otherTeam, "x@other.test", "admin")
	foreign := testutil.Save(t, f.app, "emojis", map[string]any{"name": "foreign", "teamId": otherTeam.Id, "createdById": stranger.Id, "attachmentId": attachment(otherTeam, stranger)})
	member.Post("/api/comments.add_reaction", map[string]any{"id": c.Id, "emoji": foreign.Id}).Expect(t, http.StatusForbidden)

	member.Post("/api/comments.add_reaction", map[string]any{"id": c.Id, "emoji": "smile"}).Expect(t, http.StatusBadRequest)

	// Keycap emojis and curved arrows, which the emoji picker offers.
	for _, emoji := range []string{"1️⃣", "#️⃣", "⤴️"} {
		member.Post("/api/comments.add_reaction", map[string]any{"id": c.Id, "emoji": emoji}).Expect(t, http.StatusOK)
	}
}

func TestRemoveReaction(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	for _, before := range [][]any{nil, {map[string]any{"emoji": "😄", "userIds": []any{"test-user"}}}} {
		extra := map[string]any{}
		if before != nil {
			extra["reactions"] = before
		}
		c := f.comment(t, f.member, f.doc, extra)
		member.Post("/api/comments.add_reaction", map[string]any{"id": c.Id, "emoji": "😄"}).Expect(t, http.StatusOK)

		res := member.Post("/api/comments.remove_reaction", map[string]any{"id": c.Id, "emoji": "😄"}).Expect(t, http.StatusOK)
		if res.JSON["success"] != true || f.reactions(t, c) != 0 {
			t.Fatalf("expected the reaction removed, got %v", res.JSON)
		}
		want := before
		if want == nil {
			want = []any{}
		}
		if !jsonEqual(t, f.summary(t, c), want) {
			t.Fatalf("unexpected summary %v, want %v", f.summary(t, c), want)
		}

		// A reaction that does not exist cannot be removed.
		member.Post("/api/comments.remove_reaction", map[string]any{"id": c.Id, "emoji": "😄"}).Expect(t, http.StatusForbidden)
	}
}

func TestListReactions(t *testing.T) {
	f := setup(t)
	c := f.comment(t, f.member, f.doc, nil)
	f.as(t, f.member).Post("/api/comments.add_reaction", map[string]any{"id": c.Id, "emoji": "😄"}).Expect(t, http.StatusOK)
	f.as(t, f.other).Post("/api/comments.add_reaction", map[string]any{"id": c.Id, "emoji": "🙃"}).Expect(t, http.StatusOK)

	res := f.as(t, f.member).Post("/api/reactions.list", map[string]any{"commentId": c.Id}).Expect(t, http.StatusOK)
	list := res.List()
	if len(list) != 2 || res.JSON["pagination"].(map[string]any)["total"] != float64(2) {
		t.Fatalf("expected two reactions, got %v", res.JSON)
	}
	for _, r := range list {
		if r["commentId"] != c.Id || r["user"].(map[string]any)["id"] != r["userId"] {
			t.Fatalf("unexpected reaction %v", r)
		}
	}
}

// racingStub changes the document the first time a comment is anchored, as
// an editor saving at the same moment would.
type racingStub struct {
	*content.Stub
	app   core.App
	raced bool
}

func (s *racingStub) AnchorComment(ctx context.Context, a content.CommentAnchor) (*content.Anchored, error) {
	if !s.raced {
		s.raced = true
		var docID string
		_ = s.app.DB().Select("id").From("documents").Where(dbx.NewExp("content LIKE '%brown fox%'")).Row(&docID)
		d, err := s.app.FindRecordById("documents", docID)
		if err != nil {
			return nil, err
		}
		d.Set("content", map[string]any{"type": "doc", "content": []any{
			paragraph("The quick brown fox jumps")["content"].([]any)[0],
		}})
		if err := s.app.Save(d); err != nil {
			return nil, err
		}
	}
	return s.Stub.AnchorComment(ctx, a)
}

func TestCreateAnchoredRetriesWhenTheDocumentChanges(t *testing.T) {
	app := testutil.App(t)
	stub := &racingStub{Stub: &content.Stub{}, app: app}
	deps := service.Deps{Content: stub, Collab: stub.Stub, Jobs: &testutil.Jobs{}}.WithDefaults(app)
	repo.RegisterHooks(app, deps.Events)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited, comments.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	comments.Register(app, deps)
	f := &fixture{app: app, handler: testutil.Handler(t, app)}
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	open := f.as(t, f.admin).Post("/api/collections.create", map[string]any{"name": "Open", "permission": "read_write"}).Expect(t, http.StatusOK).Data()
	doc := f.document(t, f.find(t, "collections", open["id"].(string)), map[string]any{"content": imageDocument()})

	res := f.as(t, f.member).Post("/api/comments.create", map[string]any{"documentId": doc.Id, "text": "x", "anchorText": "brown fox"}).Expect(t, http.StatusOK)

	// The mark was added to the changed document, which keeps the edit.
	stored := f.find(t, "documents", doc.Id)
	marks, _ := stub.CommentMarks(t.Context(), content.DocumentSource{Content: content.Data(stored.GetString("content"))})
	if len(marks) != 1 || marks[0].ID != res.Data()["id"] || !strings.Contains(stored.GetString("content"), "jumps") {
		t.Fatalf("expected the mark on the changed document, got %s", stored.GetString("content"))
	}
}

// anchoringStub adds an inline comment while documents.update converts its
// text, as another user commenting at the same moment would.
type anchoringStub struct {
	*content.Stub
	anchor func()
	// bases are the documents the text was applied to.
	bases []content.DocumentSource
}

func (s *anchoringStub) ApplyUpdate(ctx context.Context, u content.Update) (*content.Updated, error) {
	s.bases = append(s.bases, content.DocumentSource{State: u.State, Content: u.Content, Text: u.Text})
	if anchor := s.anchor; anchor != nil {
		s.anchor = nil
		anchor()
	}
	return s.Stub.ApplyUpdate(ctx, u)
}

func TestDocumentUpdateAppliesTextOverAnchoring(t *testing.T) {
	app := testutil.App(t)
	stub := &anchoringStub{Stub: &content.Stub{}}
	deps := service.Deps{Content: stub, Collab: stub.Stub, Jobs: &testutil.Jobs{}}.WithDefaults(app)
	repo.RegisterHooks(app, deps.Events)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited, comments.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	comments.Register(app, deps)
	f := &fixture{app: app, handler: testutil.Handler(t, app)}
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	open := f.as(t, f.admin).Post("/api/collections.create", map[string]any{"name": "Open", "permission": "read_write"}).Expect(t, http.StatusOK).Data()
	doc := f.document(t, f.find(t, "collections", open["id"].(string)), map[string]any{"content": imageDocument()})

	// Anchoring is silent, so updatedAt does not show the change: the
	// update must not overwrite the content that now carries the mark with
	// text applied to the content before it, and applies the text again
	// over the marked content, as Node applies it under the row lock.
	var commentID string
	stub.anchor = func() {
		res := f.as(t, f.member).Post("/api/comments.create", map[string]any{"documentId": doc.Id, "text": "x", "anchorText": "brown fox"}).Expect(t, http.StatusOK)
		commentID = res.Data()["id"].(string)
	}
	f.as(t, f.member).Post("/api/documents.update", map[string]any{"id": doc.Id, "text": "Replaced"}).Expect(t, http.StatusOK)
	if len(stub.bases) != 2 {
		t.Fatalf("applied the text %d times, want 2", len(stub.bases))
	}
	marks, _ := stub.CommentMarks(t.Context(), stub.bases[1])
	if len(marks) != 1 || marks[0].ID != commentID {
		t.Fatalf("expected the text applied over the comment mark, got %+v", stub.bases[1])
	}
}
