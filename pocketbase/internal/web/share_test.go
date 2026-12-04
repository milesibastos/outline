package web

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests port the /s/:id tests of server/routes/index.test.ts and the
// share cases of its content security policy tests.

const botUA = "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"

// shareFixture is a workspace with a collection, for share pages.
type shareFixture struct {
	*fixture
	team, user, collection *core.Record
}

func newShareFixture(t *testing.T) *shareFixture {
	t.Helper()
	f := &shareFixture{fixture: newFixture(t, map[string]string{})}
	f.team = testutil.Save(t, f.app, "teams", map[string]any{"name": "Acme", "sharing": true})
	f.user = testutil.User(t, f.app, f.team, "member@acme.test", "member")
	f.collection = testutil.Save(t, f.app, "collections", map[string]any{
		"name": "Docs", "urlId": "docs000001", "teamId": f.team.Id, "createdById": f.user.Id, "sharing": true,
	})
	return f
}

var docCount = 0

// doc saves a published document of the collection.
func (f *shareFixture) doc(t *testing.T, extra map[string]any) *core.Record {
	t.Helper()
	docCount++
	data := map[string]any{
		"title":               fmt.Sprintf("Shared doc %d", docCount),
		"urlId":               fmt.Sprintf("sdoc%06d", docCount),
		"teamId":              f.team.Id,
		"outlineCollectionId": f.collection.Id,
		"createdById":         f.user.Id,
		"lastModifiedById":    f.user.Id,
		"publishedAt":         types.NowDateTime(),
		"content":             `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Shared content"}]}]}`,
	}
	maps.Copy(data, extra)
	return testutil.Save(t, f.app, "documents", data)
}

// share saves a published share of the document, as buildShare does,
// with the model's allowIndexing default, which the column's differs from.
func (f *shareFixture) share(t *testing.T, doc *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"teamId": f.team.Id, "userId": f.user.Id, "documentId": doc.Id, "published": true, "allowIndexing": false}
	maps.Copy(data, extra)
	return testutil.Save(t, f.app, "shares", data)
}

// getAs sends a GET with the headers, as name: value pairs.
func (f *shareFixture) getAs(path string, header ...string) *httptest.ResponseRecorder {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return f.do(http.MethodGet, path, h)
}

func expectBody(t *testing.T, res *httptest.ResponseRecorder, contains ...string) {
	t.Helper()
	for _, want := range contains {
		if !strings.Contains(res.Body.String(), want) {
			t.Errorf("body lacks %q", want)
		}
	}
}

func TestSharePageNotFound(t *testing.T) {
	f := newShareFixture(t)
	unpublished := f.share(t, f.doc(t, nil), map[string]any{"published": false})
	deletedDoc := f.doc(t, nil)
	deleted := f.share(t, deletedDoc, nil)
	deletedDoc.Set("deletedAt", types.NowDateTime())
	if err := f.app.Save(deletedDoc); err != nil {
		t.Fatal(err)
	}

	for name, path := range map[string]string{
		"unpublished":      "/s/" + unpublished.Id,
		"missing":          "/s/junk",
		"deleted document": "/s/" + deleted.Id,
	} {
		t.Run(name, func(t *testing.T) {
			res := f.get(path)
			expectStatus(t, res, http.StatusNotFound)
			expectBody(t, res, "<title>Outline</title>", `<meta name="robots" content="noindex, nofollow" />`)
			if res.Header().Get("Link") != "" {
				t.Error("a missing share advertises a markdown form")
			}
			csp := res.Header().Get("Content-Security-Policy")
			if !strings.Contains(csp, "script-src") || !strings.Contains(csp, "nonce-") {
				t.Errorf("unexpected policy %q", csp)
			}
		})
	}
}

func TestSharePage(t *testing.T) {
	f := newShareFixture(t)
	doc := f.doc(t, map[string]any{"summary": "What it is about"})
	share := f.share(t, doc, nil)

	res := f.get("/s/" + share.Id)
	expectStatus(t, res, http.StatusOK)
	expectBody(t, res,
		"<title>"+doc.GetString("title")+"</title>",
		`<meta name="robots" content="noindex, nofollow" />`,
		`<link rel="canonical" href="https://outline.example.com/s/`+share.Id+`" />`,
		`<meta property="og:title" content="`+doc.GetString("title")+`" />`,
		`<meta property="og:description" content="What it is about" />`,
		`<link rel="sitemap" type="application/xml" href="/api/shares.sitemap?id=`+share.Id+`">`,
		`"isShare":true`,
	)
	if strings.Contains(res.Body.String(), `rel="manifest"`) {
		t.Error("a share page has the app's manifest")
	}

	// Nested document route.
	res = f.get("/s/" + share.Id + "/doc/" + doc.GetString("urlId"))
	expectStatus(t, res, http.StatusOK)
	expectBody(t, res, "<title>"+doc.GetString("title")+"</title>")
}

func TestSharePageRendersContentForBots(t *testing.T) {
	f := newShareFixture(t)
	attachment := testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": f.team.Id, "userId": f.user.Id, "key": "uploads/" + f.user.Id + "/a.png",
		"contentType": "image/png", "size": 1, "acl": "private",
	})
	redirect := "/api/attachments.redirect?id=" + attachment.Id
	doc := f.doc(t, map[string]any{
		"content": `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Shared content"}]},{"type":"paragraph","content":[{"type":"text","text":"` + redirect + `"}]}]}`,
	})
	share := f.share(t, doc, nil)

	res := f.getAs("/s/"+share.Id, "User-Agent", botUA)
	expectStatus(t, res, http.StatusOK)
	expectBody(t, res, `<div id="content"`, "<h1 dir=\"ltr\">"+doc.GetString("title")+"</h1>", "Shared content", "/api/files.get?sig=")
	body := res.Body.String()
	start := strings.Index(body, "<article>")
	if start < 0 {
		t.Fatal("the page has no rendered article")
	}
	if strings.Contains(body[start:], redirect) {
		t.Error("the attachment link should be signed")
	}

	browser := f.getAs("/s/"+share.Id, "User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36")
	expectStatus(t, browser, http.StatusOK)
	expectBody(t, browser, "<title>"+doc.GetString("title")+"</title>")
	if strings.Contains(browser.Body.String(), `<div id="content"`) {
		t.Error("browsers should not get the rendered content")
	}
}

func TestSharePageRendersUpdatedContent(t *testing.T) {
	f := newShareFixture(t)
	doc := f.doc(t, map[string]any{"content": `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"First version"}]}]}`})
	share := f.share(t, doc, nil)
	expectBody(t, f.getAs("/s/"+share.Id, "User-Agent", botUA), "First version")
	firstKey := "share-content:" + doc.Id + ":" + doc.GetString("updatedAt")
	if _, ok := cache.Default.Get(firstKey); !ok {
		t.Fatal("the first version should be cached")
	}

	doc.Set("content", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Second version"}]}]}`)

	// An autodate field ignores Set, and the save keeps a value set raw, so
	// the new version has its own cache key even within one millisecond.
	doc.SetRaw("updatedAt", types.NowDateTime().Add(time.Second))
	if err := f.app.Save(doc); err != nil {
		t.Fatal(err)
	}
	expectBody(t, f.getAs("/s/"+share.Id, "User-Agent", botUA), "Second version")
	if _, ok := cache.Default.Get(firstKey); ok {
		t.Error("the first version should leave the cache once the second is cached")
	}
}

func TestSharePageIndexing(t *testing.T) {
	f := newShareFixture(t)
	for allow, want := range map[bool]string{true: "index, follow", false: "noindex, nofollow"} {
		share := f.share(t, f.doc(t, nil), map[string]any{"allowIndexing": allow})
		res := f.get("/s/" + share.Id)
		expectStatus(t, res, http.StatusOK)
		expectBody(t, res, `<meta name="robots" content="`+want+`" />`)
	}
}

func TestSharePageMarkdown(t *testing.T) {
	f := newShareFixture(t)
	doc := f.doc(t, nil)
	share := f.share(t, doc, nil)
	heading := "# " + doc.GetString("title")

	for name, res := range map[string]*httptest.ResponseRecorder{
		"Accept": f.getAs("/s/"+share.Id, "Accept", "text/markdown"),
		".md":    f.get("/s/" + share.Id + ".md"),
	} {
		t.Run(name, func(t *testing.T) {
			expectStatus(t, res, http.StatusOK)
			if ct := res.Header().Get("Content-Type"); !strings.Contains(ct, "text/markdown") {
				t.Errorf("Content-Type = %q", ct)
			}
			if !strings.Contains(res.Header().Get("Vary"), "Accept") || res.Header().Get("Cache-Control") != "no-cache, must-revalidate" {
				t.Errorf("unexpected headers %v", res.Header())
			}
			expectBody(t, res, heading, "Shared content")
		})
	}

	res := f.getAs("/s/"+share.Id, "Accept", "text/html, text/markdown")
	expectStatus(t, res, http.StatusOK)
	if ct := res.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestSharePageAdvertisesMarkdown(t *testing.T) {
	f := newShareFixture(t)
	doc := f.doc(t, nil)
	share := f.share(t, doc, nil)
	origin := "http://outline.example.com"

	res := f.get("/s/" + share.Id)
	if !strings.Contains(res.Header().Get("Vary"), "Accept") {
		t.Error("the page does not vary on Accept")
	}
	md := origin + "/s/" + share.Id + ".md"
	if got := res.Header().Get("Link"); got != "<"+md+`>; rel="alternate"; type="text/markdown"` {
		t.Errorf("Link = %q", got)
	}
	expectBody(t, res, `<link rel="alternate" type="text/markdown" href="`+md+`" />`)

	nested := "/s/" + share.Id + "/doc/" + doc.GetString("urlId")
	if got := f.get(nested).Header().Get("Link"); got != "<"+origin+nested+`.md>; rel="alternate"; type="text/markdown"` {
		t.Errorf("Link = %q", got)
	}
}

func TestSharePageMarkdownListsChildDocuments(t *testing.T) {
	f := newShareFixture(t)
	parent := f.doc(t, nil)
	child1 := f.doc(t, map[string]any{"title": "Child Document 1", "parentDocumentId": parent.Id})
	child2 := f.doc(t, map[string]any{"title": "Child Document 2", "parentDocumentId": parent.Id})
	node := func(d *core.Record, children ...map[string]any) map[string]any {
		return map[string]any{"id": d.Id, "title": d.GetString("title"), "url": "/doc/" + d.GetString("urlId"), "children": children}
	}
	f.collection.Set("documentStructure", []any{node(parent, node(child1), node(child2))})
	if err := f.app.Save(f.collection); err != nil {
		t.Fatal(err)
	}

	with := f.share(t, parent, map[string]any{"includeChildDocuments": true})
	res := f.getAs("/s/"+with.Id, "Accept", "text/markdown")
	expectStatus(t, res, http.StatusOK)
	expectBody(t, res, "# "+parent.GetString("title"), "---", "**Documents**", "[Child Document 1]", "[Child Document 2]")

	other := f.doc(t, nil)
	without := f.share(t, other, map[string]any{"includeChildDocuments": false})
	res = f.getAs("/s/"+without.Id, "Accept", "text/markdown")
	expectStatus(t, res, http.StatusOK)
	if strings.Contains(res.Body.String(), "**Documents**") {
		t.Error("a share without child documents lists them")
	}
}

func TestSharePageOfAnotherWorkspace(t *testing.T) {
	f := newShareFixture(t)
	doc := f.doc(t, nil)
	share := f.share(t, doc, nil)

	// Self-hosted, the newest workspace is the request's.
	testutil.Team(t, f.app, "Newer")
	res := f.get("/s/" + share.Id + ".md")
	expectStatus(t, res, http.StatusNotFound)
	if strings.Contains(res.Body.String(), doc.GetString("title")) {
		t.Error("the page shows another workspace's document")
	}
}

func TestSharePageFraming(t *testing.T) {
	f := newShareFixture(t)
	share := f.share(t, f.doc(t, nil), nil)
	res := f.get("/s/" + share.Id)
	expectStatus(t, res, http.StatusOK)
	if csp := res.Header().Get("Content-Security-Policy"); strings.Contains(csp, "frame-ancestors") {
		t.Errorf("shares should be framable, got %q", csp)
	}
	if res.Header().Get("X-Frame-Options") != "" {
		t.Error("X-Frame-Options is set")
	}
	if csp := f.get("/home").Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Errorf("app pages should only be framed by the same origin, got %q", csp)
	}

	f.team.Set("preferences", map[string]any{"preventDocumentEmbedding": true})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	if csp := f.get("/s/" + share.Id).Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Errorf("embedding is prevented, got %q", csp)
	}
}

func TestSharePageRedirectsToTheURLID(t *testing.T) {
	f := newShareFixture(t)
	doc := f.doc(t, nil)
	share := f.share(t, doc, map[string]any{"urlId": "my-page"})
	res := f.get("/s/" + share.Id)
	if res.Code != http.StatusTemporaryRedirect || res.Header().Get("Location") != "https://outline.example.com/s/my-page" {
		t.Fatalf("expected a redirect to the urlId, got %d %q", res.Code, res.Header().Get("Location"))
	}
	expectStatus(t, f.get("/s/my-page"), http.StatusOK)

	// A link into the shared tree keeps its document and format.
	slug := doc.GetString("urlId")
	res = f.get("/s/" + share.Id + "/doc/" + slug + ".md?x=1")
	if res.Code != http.StatusTemporaryRedirect || res.Header().Get("Location") != "https://outline.example.com/s/my-page/doc/"+slug+".md?x=1" {
		t.Fatalf("expected a redirect to the document, got %d %q", res.Code, res.Header().Get("Location"))
	}
}

func TestSharePageTrailingSlash(t *testing.T) {
	f := newShareFixture(t)
	doc := f.doc(t, nil)
	share := f.share(t, doc, nil)
	res := f.get("/s/" + share.Id + "/doc/" + doc.GetString("urlId") + "/")
	expectStatus(t, res, http.StatusOK)
	expectBody(t, res, `<link rel="canonical" href="https://outline.example.com/s/`+share.Id+`/doc/`)
}

func TestSharePageMarkdownHeading(t *testing.T) {
	f := newShareFixture(t)
	share := f.share(t, f.doc(t, map[string]any{"title": "Launch", "icon": "🚀"}), nil)
	res := f.get("/s/" + share.Id + ".md")
	expectStatus(t, res, http.StatusOK)
	if !strings.HasPrefix(res.Body.String(), "# 🚀 Launch\n\n") {
		t.Errorf("unexpected markdown %q", res.Body.String())
	}
}

func TestSharePageWithAnUppercaseID(t *testing.T) {
	f := newShareFixture(t)
	share := f.share(t, f.doc(t, nil), nil)
	expectStatus(t, f.get("/s/"+strings.ToUpper(share.Id)), http.StatusOK)
}

func TestSharePageCountsViews(t *testing.T) {
	f := newShareFixture(t)
	share := f.share(t, f.doc(t, nil), nil)
	f.getAs("/s/"+share.Id, "User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36")
	f.getAs("/s/"+share.Id, "User-Agent", botUA)
	rec, err := f.app.FindRecordById("shares", share.Id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.GetInt("views") != 1 || rec.GetDateTime("lastAccessedAt").IsZero() {
		t.Fatalf("expected one view, got %d", rec.GetInt("views"))
	}
}

func TestLegacyShareLinks(t *testing.T) {
	f := newShareFixture(t)
	res := f.get("/share/abc/doc/x?y=1")
	if res.Code != http.StatusMovedPermanently || res.Header().Get("Location") != "/s/abc/doc/x?y=1" {
		t.Fatalf("expected a redirect, got %d %q", res.Code, res.Header().Get("Location"))
	}

	// Escapes are kept, so an escaped "?" stays part of the path.
	res = f.get("/share/abc/doc/x%3Fy")
	if res.Code != http.StatusMovedPermanently || res.Header().Get("Location") != "/s/abc/doc/x%3Fy" {
		t.Fatalf("expected an escaped redirect, got %d %q", res.Code, res.Header().Get("Location"))
	}
}

func TestSitemapWithoutARootShare(t *testing.T) {
	expectStatus(t, newShareFixture(t).get("/sitemap.xml"), http.StatusNotFound)
}

func TestPrefersMarkdown(t *testing.T) {
	for accept, want := range map[string]bool{
		"text/markdown":                             true,
		"text/html, text/markdown":                  false,
		"text/markdown, text/html":                  true,
		"text/html;q=0.5, text/markdown":            true,
		"text/*, text/markdown;q=0.1":               false,
		"*/*":                                       false,
		"application/json, text/markdown;q=0":       false,
		"text/markdown;q=0.9, text/html;q=0.8":      true,
		"text/plain, text/markdown, */*;q=0.1":      true,
		"text/html,application/xhtml+xml,*/*;q=0.8": false,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept", accept)
		if got := prefersMarkdown(r, ""); got != want {
			t.Errorf("prefersMarkdown(%q) = %v", accept, got)
		}
	}
}
