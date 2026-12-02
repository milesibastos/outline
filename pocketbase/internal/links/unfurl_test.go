package links

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

const baseURL = "https://app.outline.test"

func docURL(d *core.Record) string {
	return urls.DocumentPath(d.GetString("title"), d.GetString("urlId"))
}

// sharedDoc is a published document of the member in a collection that
// allows sharing.
func (f *fixture) sharedDoc(t *testing.T, extra map[string]any) *core.Record {
	testutil.Set(t, f.app, f.team, "sharing", true)
	c := testutil.Collection(t, f.app, f.member, "Open", "read_write")
	testutil.Set(t, f.app, c, "sharing", true)
	return testutil.Document(t, f.app, c, f.member, "Doc", extra)
}

func (f *fixture) share(t *testing.T, data map[string]any) *core.Record {
	data["teamId"], data["userId"], data["published"] = f.team.Id, f.member.Id, true
	return testutil.Save(t, f.app, "shares", data)
}

func unfurl(t *testing.T, c *testutil.Client, body map[string]any, status int) map[string]any {
	t.Helper()
	return c.Post("/api/urls.unfurl", body).Expect(t, status).JSON
}

func TestUnfurlValidation(t *testing.T) {
	f := setup(t)
	mention := "mention://2767ba0e-ac5c-4533-b9cf-4f5fc456600e/user/34095ac1-c808-45c0-8c6e-6c554497de64"

	// should fail with status 400 bad request when url is invalid
	f.user.Post("/api/urls.unfurl", map[string]any{"url": "/doc/foo-bar"}).ExpectError(t, http.StatusBadRequest, "url: Invalid URL")

	// should fail with status 400 bad request when mention url is invalid
	f.user.Post("/api/urls.unfurl", map[string]any{"url": "mention://1/foo/1"}).ExpectError(t, http.StatusBadRequest, "url: Must be a valid url")

	// should fail with status 400 bad request when mention url is supplied without documentId
	f.user.Post("/api/urls.unfurl", map[string]any{"url": mention}).ExpectError(t, http.StatusBadRequest, "body: documentId required")
	f.user.Post("/api/urls.unfurl", map[string]any{"url": "https://example.com", "documentId": "not a slug"}).Expect(t, http.StatusBadRequest)

	// Only public share URLs unfurl without a session.
	testutil.Anonymous(t, f.handler).Post("/api/urls.unfurl", map[string]any{"url": baseURL + "/doc/x-abcdefghij"}).Expect(t, http.StatusUnauthorized)

	// External URLs need unfurl plugins, which the Go server has none of.
	f.user.Post("/api/urls.unfurl", map[string]any{"url": "https://example.com/page"}).Expect(t, http.StatusNoContent)
}

func TestUnfurlMention(t *testing.T) {
	f := setup(t)
	mention := func(id string) string { return "mention://2767ba0e-ac5c-4533-b9cf-4f5fc456600e/user/" + id }
	c := testutil.Collection(t, f.app, f.member, "Open", "read_write")
	doc := testutil.Document(t, f.app, c, f.member, "Doc", map[string]any{"insightsEnabled": false})

	// should fail with status 404 not found when mention user does not exist
	f.user.Post("/api/urls.unfurl", map[string]any{"url": mention("34095ac1-c808-45c0-8c6e-6c554497de64"), "documentId": doc.Id}).
		ExpectError(t, http.StatusNotFound, "Mentioned user does not exist")

	// should fail with status 404 not found when document does not exist
	mentioned := testutil.User(t, f.app, f.team, "mentioned@acme.test", "member")
	f.user.Post("/api/urls.unfurl", map[string]any{"url": mention(mentioned.Id), "documentId": "2767ba0e-ac5c-4533-b9cf-4f5fc456600e"}).
		ExpectError(t, http.StatusNotFound, "Document does not exist")

	// should fail with status 403 forbidden when user is not authorized to read mentioned user info
	outsider := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "out@other.test", "member")
	f.user.Post("/api/urls.unfurl", map[string]any{"url": mention(outsider.Id), "documentId": doc.Id}).
		ExpectError(t, http.StatusForbidden, "Authorization error")

	// should succeed with status 200 ok when valid mention url is supplied
	data := unfurl(t, f.user, map[string]any{"url": mention(mentioned.Id), "documentId": doc.Id}, http.StatusOK)
	if data["type"] != "mention" || data["name"] != mentioned.GetString("name") || data["lastActive"] != "Never logged in" {
		t.Fatalf("unexpected mention %v", data)
	}

	// A user who never viewed the document reads as such when insights are enabled.
	testutil.Set(t, f.app, doc, "insightsEnabled", true)
	if data := unfurl(t, f.user, map[string]any{"url": mention(mentioned.Id), "documentId": doc.Id}, http.StatusOK); data["lastActive"] != "Never logged in • Never viewed" {
		t.Fatalf("unexpected activity %v", data)
	}
	testutil.Set(t, f.app, doc, "insightsEnabled", false)

	// should not include the mentioned user's viewing activity when insights are disabled
	testutil.Save(t, f.app, "views", map[string]any{"userId": mentioned.Id, "documentId": doc.Id, "count": 1})
	if data := unfurl(t, f.user, map[string]any{"url": mention(mentioned.Id), "documentId": doc.Id}, http.StatusOK); strings.Contains(data["lastActive"].(string), "iewed") {
		t.Fatalf("unexpected activity %v", data)
	}

	// should include the mentioned user's viewing activity when insights are enabled
	testutil.Set(t, f.app, doc, "insightsEnabled", true)
	if data := unfurl(t, f.user, map[string]any{"url": mention(mentioned.Id), "documentId": doc.Id}, http.StatusOK); data["lastActive"] != "Never logged in • Viewed just now" {
		t.Fatalf("unexpected activity %v", data)
	}

	// A group mention lists the first members.
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Eng", "teamId": f.team.Id, "createdById": f.member.Id})
	testutil.Save(t, f.app, "group_users", map[string]any{"groupId": group.Id, "userId": mentioned.Id, "createdById": f.member.Id})
	data = unfurl(t, f.user, map[string]any{"url": "mention://group/" + group.Id, "documentId": doc.Id}, http.StatusOK)
	if users := data["users"].([]any); data["type"] != "group" || data["memberCount"] != float64(1) || len(users) != 1 {
		t.Fatalf("unexpected group %v", data)
	}

	// Suspended and deleted members are not counted (Group.memberCount).
	suspended := testutil.User(t, f.app, f.team, "suspended@acme.test", "member")
	testutil.Set(t, f.app, suspended, "suspendedAt", types.NowDateTime())
	deleted := testutil.User(t, f.app, f.team, "deleted@acme.test", "member")
	testutil.Set(t, f.app, deleted, "deletedAt", types.NowDateTime())
	for _, u := range []*core.Record{suspended, deleted} {
		testutil.Save(t, f.app, "group_users", map[string]any{"groupId": group.Id, "userId": u.Id, "createdById": f.member.Id})
	}
	if data := unfurl(t, f.user, map[string]any{"url": "mention://group/" + group.Id, "documentId": doc.Id}, http.StatusOK); data["memberCount"] != float64(1) {
		t.Fatalf("unexpected member count %v", data)
	}

	// An empty documentId is refused after the authentication check.
	f.user.Post("/api/urls.unfurl", map[string]any{"url": mention(mentioned.Id), "documentId": ""}).
		ExpectError(t, http.StatusBadRequest, "Document ID is required to unfurl a mention")
	testutil.Anonymous(t, f.handler).Post("/api/urls.unfurl", map[string]any{"url": mention(mentioned.Id), "documentId": ""}).
		Expect(t, http.StatusUnauthorized)
}

func TestUnfurlDocument(t *testing.T) {
	f := setup(t)
	c := testutil.Collection(t, f.app, f.member, "Open", "read_write")

	// should return 204 when internal document url points to non-existent document
	unfurl(t, f.user, map[string]any{"url": baseURL + "/doc/non-existent-doc-abc123"}, http.StatusNoContent)

	// should succeed with status 200 ok when valid document url is supplied
	doc := testutil.Document(t, f.app, c, f.member, "Doc", map[string]any{"summary": "A summary"})
	data := unfurl(t, f.user, map[string]any{"url": baseURL + docURL(doc), "documentId": doc.Id}, http.StatusOK)
	if data["type"] != "document" || data["title"] != "Doc" || data["id"] != doc.Id || data["summary"] != "A summary" ||
		data["url"] != docURL(doc) || !strings.HasPrefix(data["lastActivityByViewer"].(string), "You created ") {
		t.Fatalf("unexpected document %v", data)
	}

	// should return the section content when document url targets a heading
	section := testutil.Document(t, f.app, c, f.member, "Sections", map[string]any{"content": json.RawMessage(`{"type":"doc","content":[
		{"type":"paragraph","content":[{"type":"text","text":"Intro paragraph."}]},
		{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Installation"}]},
		{"type":"paragraph","content":[{"type":"text","text":"Install instructions here."}]},
		{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Usage"}]},
		{"type":"paragraph","content":[{"type":"text","text":"Usage instructions here."}]}]}`)})
	data = unfurl(t, f.user, map[string]any{"url": baseURL + docURL(section) + "#h-installation", "documentId": section.Id}, http.StatusOK)

	// The test converter writes plain text where the sidecar writes "## Installation".
	if data["url"] != docURL(section)+"#h-installation" || data["summary"] != "Installation\n\nInstall instructions here." {
		t.Fatalf("unexpected section %v", data)
	}

	// Without an anchor, the summary is the second line of the plain text.
	if data := unfurl(t, f.user, map[string]any{"url": baseURL + docURL(section)}, http.StatusOK); data["summary"] != "Installation" {
		t.Fatalf("unexpected summary %v", data)
	}

	// should succeed when document url is on the team custom domain
	testutil.Set(t, f.app, f.team, "domain", "docs.acme.test")
	if data := unfurl(t, f.user, map[string]any{"url": "https://docs.acme.test" + docURL(doc)}, http.StatusOK); data["id"] != doc.Id {
		t.Fatalf("unexpected document %v", data)
	}

	// A document the user cannot read does not unfurl.
	private := testutil.Collection(t, f.app, testutil.User(t, f.app, f.team, "owner@acme.test", "admin"), "Private", "")
	hidden := testutil.Document(t, f.app, private, f.member, "Hidden", nil)
	unfurl(t, f.user, map[string]any{"url": baseURL + docURL(hidden)}, http.StatusNoContent)

	// A document without stored content is read from its markdown text, as
	// DocumentHelper.toProsemirror does.
	legacy := testutil.Document(t, f.app, c, f.member, "Legacy", map[string]any{"version": 1, "text": "First line\n\nSecond line"})
	testutil.Set(t, f.app, legacy, "content", nil)
	if data := unfurl(t, f.user, map[string]any{"url": " " + baseURL + docURL(legacy) + " "}, http.StatusOK); data["summary"] != "First line" {
		t.Fatalf("unexpected summary %v", data)
	}
}

// leafConverter is the test converter with the sidecar's plain text of
// mentions, which add their leafText as ProseMirror's textContent does.
type leafConverter struct{ content.Stub }

func (leafConverter) ProsemirrorToPlainText(_ context.Context, data content.Data) (string, error) {
	var doc pmNode
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", err
	}
	var b strings.Builder
	var walk func(n pmNode)
	walk = func(n pmNode) {
		switch n.Type {
		case "text":
			b.WriteString(n.Text)
		case "mention":
			label, _ := n.Attrs["label"].(string)
			b.WriteString("@" + label)
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return b.String(), nil
}

func TestSectionMarkdownLeafText(t *testing.T) {
	u := &unfurler{content: &leafConverter{}}
	var root pmNode
	err := json.Unmarshal([]byte(`{"type":"doc","content":[
		{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Meet "},{"type":"mention","attrs":{"type":"user","label":"Alice"}}]},
		{"type":"paragraph","content":[{"type":"text","text":"Notes."}]},
		{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Other"}]}]}`), &root)
	if err != nil {
		t.Fatal(err)
	}

	// The heading's anchor includes the mention, as the editor's does.
	got, err := u.sectionMarkdown(context.Background(), root, "#h-meet-alice")
	if err != nil || !strings.Contains(got, "Notes.") || strings.Contains(got, "Other") {
		t.Fatalf("unexpected section %q, %v", got, err)
	}
}

func TestUnfurlShare(t *testing.T) {
	f := setup(t)
	doc := f.sharedDoc(t, nil)
	share := f.share(t, map[string]any{"documentId": doc.Id})
	shareURL := baseURL + "/s/" + share.Id + "/doc/" + doc.GetString("urlId")

	// should succeed with status 200 ok when valid share url is supplied, and
	// should return share-scoped url in unfurl response
	data := unfurl(t, f.user, map[string]any{"url": shareURL}, http.StatusOK)
	if data["type"] != "document" || data["id"] != doc.Id || data["title"] != "Doc" ||
		!strings.Contains(data["url"].(string), "/s/"+share.Id+"/doc/") {
		t.Fatalf("unexpected share %v", data)
	}

	// should not include last activity for a share url the user can read
	if _, ok := data["lastActivityByViewer"]; ok {
		t.Fatalf("unexpected activity %v", data)
	}

	// should succeed with status 200 ok for share url without authentication
	if data := unfurl(t, testutil.Anonymous(t, f.handler), map[string]any{"url": shareURL}, http.StatusOK); data["id"] != doc.Id {
		t.Fatalf("unexpected share %v", data)
	}

	// should succeed with status 200 ok when share url of another team is supplied
	outsider := testutil.NewClient(t, f.app, f.handler, testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "out@other.test", "member"))
	if data := unfurl(t, outsider, map[string]any{"url": shareURL}, http.StatusOK); data["id"] != doc.Id {
		t.Fatalf("unexpected share %v", data)
	}

	// should succeed with status 200 ok when share url with urlId is supplied
	testutil.Set(t, f.app, share, "urlId", "test-share")
	if data := unfurl(t, f.user, map[string]any{"url": baseURL + "/s/test-share/doc/" + doc.GetString("urlId")}, http.StatusOK); data["id"] != doc.Id ||
		!strings.Contains(data["url"].(string), "/s/test-share/doc/") {
		t.Fatalf("unexpected share %v", data)
	}

	// should return 404 for share url with an invalid document slug
	testutil.Set(t, f.app, share, "includeChildDocuments", true)
	unfurl(t, f.user, map[string]any{"url": baseURL + "/s/" + share.Id + "/doc/invalid"}, http.StatusNotFound)

	// should return 204 for collection share url without document
	c := testutil.Collection(t, f.app, f.member, "Shared", "read_write")
	testutil.Set(t, f.app, c, "sharing", true)
	collectionShare := f.share(t, map[string]any{"outlineCollectionId": c.Id})
	unfurl(t, f.user, map[string]any{"url": baseURL + "/s/" + collectionShare.Id}, http.StatusNoContent)
}

func TestUnfurlPreviewImage(t *testing.T) {
	f := setup(t)
	withImage := func(src string) *core.Record {
		return f.sharedDoc(t, map[string]any{"content": map[string]any{"type": "doc", "content": []any{
			map[string]any{"type": "paragraph", "content": []any{
				map[string]any{"type": "image", "attrs": map[string]any{"src": src, "alt": "", "width": 400, "height": 300}},
			}},
		}}})
	}
	attachment := func(teamID string) *core.Record {
		return testutil.Save(t, f.app, "attachments", map[string]any{
			"teamId": teamID, "userId": f.member.Id, "key": "uploads/" + types.NowDateTime().String() + "/a.png",
			"contentType": "image/png", "size": 10, "acl": "private",
		})
	}
	redirect := func(a *core.Record) string { return "/api/attachments.redirect?id=" + a.Id }

	// should return the redirect url for a team member
	a := attachment(f.team.Id)
	doc := withImage(redirect(a))
	if data := unfurl(t, f.user, map[string]any{"url": baseURL + "/doc/" + doc.GetString("urlId")}, http.StatusOK); data["thumbnailUrl"] != redirect(a) {
		t.Fatalf("unexpected thumbnail %v", data)
	}

	// should return a signed url for a public share
	share := f.share(t, map[string]any{"documentId": doc.Id})
	anonymous := testutil.Anonymous(t, f.handler)
	data := unfurl(t, anonymous, map[string]any{"url": baseURL + "/s/" + share.Id + "/doc/" + doc.GetString("urlId")}, http.StatusOK)
	if thumb, _ := data["thumbnailUrl"].(string); thumb == "" || strings.Contains(thumb, "attachments.redirect") {
		t.Fatalf("unexpected thumbnail %v", data)
	}

	// should not sign an attachment from another team for a public share
	foreign := attachment(testutil.Team(t, f.app, "Other").Id)
	doc = withImage(redirect(foreign))
	share = f.share(t, map[string]any{"documentId": doc.Id})
	data = unfurl(t, anonymous, map[string]any{"url": baseURL + "/s/" + share.Id + "/doc/" + doc.GetString("urlId")}, http.StatusOK)
	if data["thumbnailUrl"] != redirect(foreign) {
		t.Fatalf("unexpected thumbnail %v", data)
	}
}
