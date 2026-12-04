package revisions_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// --- revisions.export (revisions.test.ts) -----------------------------------

const imageID = "6f1c1e3a-0000-4000-8000-000000000001"

// exportedDoc creates a document titled title whose content links to the
// attachment imageID, stored as name, and a revision of it.
func (f *fixture) exportedDoc(t *testing.T, title, name string) *core.Record {
	t.Helper()
	key := "uploads/" + f.member.Id + "/" + imageID + "/" + name
	testutil.Save(t, f.app, "attachments", map[string]any{
		"id": imageID, "teamId": f.team.Id, "userId": f.member.Id, "key": key,
		"contentType": "image/png", "size": 10, "acl": "private",
	})
	if err := files.NewStorage(f.app, testFiles.KeyPrefix).Store(key, []byte("image-data")); err != nil {
		t.Fatal(err)
	}
	doc := f.doc(t, f.open, f.member)
	url := files.RedirectURL(imageID)
	f.save(t, doc, map[string]any{"title": title, "content": map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "paragraph", "content": []any{map[string]any{
			"type": "text", "text": url,
			"marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": url}}},
		}}},
	}}})
	return f.revision(t, doc, f.member, nil)
}

// export calls revisions.export as user with the Accept header.
func (f *fixture) export(t *testing.T, user *core.Record, accept, id string) testutil.Response {
	t.Helper()
	c := f.as(t, user)
	if accept != "" {
		c.Header.Set("Accept", accept)
	}
	return c.Post("/api/revisions.export", map[string]any{"id": id})
}

// should stream a zip when the revision has attachments
func TestExportZip(t *testing.T) {
	f := setup(t)
	rev := f.exportedDoc(t, "Export Test", "map.png")

	res := f.export(t, f.member, "text/markdown", rev.Id).Expect(t, http.StatusOK)
	if got := res.Header().Get("Content-Disposition"); got != `attachment; filename="export-test.zip"` {
		t.Fatalf("unexpected disposition %q", got)
	}
	location := "attachments/" + imageID + ".png"
	entries := testutil.Unzip(t, res)
	if got := testutil.EntryNames(entries); !slices.Equal(got, []string{location, "export-test.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}
	md := entries["export-test.md"]
	if entries[location] != "image-data" || !strings.Contains(md, location) || strings.Contains(md, files.RedirectURL(imageID)) {
		t.Fatalf("unexpected entries %v", entries)
	}

	// HTML inlines no images in a revision export: they go into the zip.
	res = f.export(t, f.member, "text/html", rev.Id).Expect(t, http.StatusOK)
	if got := testutil.EntryNames(testutil.Unzip(t, res)); !slices.Equal(got, []string{location, "export-test.html"}) {
		t.Fatalf("unexpected entries %v", got)
	}
}

func TestExportTextBundle(t *testing.T) {
	f := setup(t)

	// should stream a textpack when TextBundle is requested
	rev := f.exportedDoc(t, "Export Test", "photo.png")
	res := f.export(t, f.member, "application/x-textbundle", rev.Id).Expect(t, http.StatusOK)
	if got := res.Header().Get("Content-Disposition"); got != `attachment; filename="export-test.textpack"` {
		t.Fatalf("unexpected disposition %q", got)
	}
	const bundle = "export-test.textbundle"
	entries := testutil.Unzip(t, res)
	want := []string{bundle + "/assets/photo.png", bundle + "/info.json", bundle + "/text.markdown"}
	if got := testutil.EntryNames(entries); !slices.Equal(got, want) {
		t.Fatalf("unexpected entries %v", got)
	}
	if entries[bundle+"/assets/photo.png"] != "image-data" || !strings.Contains(entries[bundle+"/text.markdown"], "assets/photo.png") {
		t.Fatalf("unexpected entries %v", entries)
	}

	// The bundle points back at the revision it was built from, rather than
	// the current version of the document.
	var info map[string]any
	if err := json.Unmarshal([]byte(entries[bundle+"/info.json"]), &info); err != nil {
		t.Fatal(err)
	}
	source, _ := info["sourceURL"].(string)
	if info["type"] != "net.daringfireball.markdown" || !strings.HasSuffix(source, "/history/"+rev.Id) {
		t.Fatalf("unexpected info %v", info)
	}

	// should stream a textpack when TextBundle is requested for a revision
	// with no attachments
	doc := f.doc(t, f.open, f.member)
	f.save(t, doc, map[string]any{"title": "Plain Export"})
	plain := f.revision(t, doc, f.member, nil)
	entries = testutil.Unzip(t, f.export(t, f.member, "application/x-textbundle", plain.Id).Expect(t, http.StatusOK))
	if got := testutil.EntryNames(entries); !slices.Equal(got, []string{"plain-export.textbundle/info.json", "plain-export.textbundle/text.markdown"}) {
		t.Fatalf("unexpected entries %v", got)
	}

	// Unlike documents.export, a TextBundle asked for along with Markdown
	// is streamed.
	res = f.export(t, f.member, "text/markdown, application/x-textbundle", plain.Id).Expect(t, http.StatusOK)
	if got := res.Header().Get("Content-Disposition"); got != `attachment; filename="plain-export.textpack"` {
		t.Fatalf("unexpected disposition %q", got)
	}
}

func TestExportFormats(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	rev := f.revision(t, doc, f.member, nil)

	// The revision is exported, not the document as it is now.
	f.save(t, doc, map[string]any{"title": "Renamed"})

	// should return revision as markdown by default
	const markdown = "# Plans\n\nHello world"
	if got := f.export(t, f.member, "", rev.Id).Expect(t, http.StatusOK).JSON["data"]; got != markdown {
		t.Fatalf("unexpected markdown %q", got)
	}

	// should return revision as markdown with accept header
	res := f.export(t, f.member, "text/markdown", rev.Id).Expect(t, http.StatusOK)
	if res.Header().Get("Content-Type") != "text/markdown" || res.Header().Get("Content-Disposition") != `attachment; filename="plans.md"` || res.Body.String() != markdown {
		t.Fatalf("unexpected export %v %q", res.Header(), res.Body.String())
	}

	// should return revision as html with accept header
	res = f.export(t, f.member, "text/html", rev.Id).Expect(t, http.StatusOK)
	if res.Header().Get("Content-Type") != "text/html" || !strings.Contains(res.Body.String(), "Plans") || strings.Contains(res.Body.String(), "Renamed") {
		t.Fatalf("unexpected html %v %q", res.Header(), res.Body.String())
	}

	// PDF export is not in the community edition, and is checked before
	// Markdown.
	f.export(t, f.member, "application/pdf", rev.Id).Expect(t, http.StatusPaymentRequired)
	f.export(t, f.member, "text/markdown, application/pdf", rev.Id).Expect(t, http.StatusPaymentRequired)
}

func TestExportAuthorization(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.admin)
	rev := f.revision(t, doc, f.admin, nil)

	// should require authorization without token
	f.as(t, nil).Post("/api/revisions.export", map[string]any{"id": rev.Id}).Expect(t, http.StatusUnauthorized)

	// should require authorization with incorrect token
	outsider := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "outsider@other.test", "member")
	f.export(t, outsider, "", rev.Id).Expect(t, http.StatusForbidden)

	// should allow viewer to export when enabled for team (the default)
	f.export(t, f.viewer, "", rev.Id).Expect(t, http.StatusOK)

	// should not allow viewer to export when disabled for team
	f.save(t, f.team, map[string]any{"preferences": map[string]any{"viewersCanExport": false}})
	f.export(t, f.viewer, "", rev.Id).Expect(t, http.StatusForbidden)

	// A missing revision, or a revision of a template or of a deleted
	// document, is not found.
	tmpl := f.doc(t, f.open, f.admin)
	tmplRev := f.revision(t, tmpl, f.admin, nil)
	f.save(t, tmpl, map[string]any{"template": true})
	f.export(t, f.admin, "", tmplRev.Id).Expect(t, http.StatusNotFound)
	f.export(t, f.admin, "", "0b4f1c1e-0000-4000-8000-00000000dead").Expect(t, http.StatusNotFound)
	f.save(t, doc, map[string]any{"deletedAt": types.NowDateTime(), "deletedById": f.admin.Id})
	f.export(t, f.admin, "", rev.Id).Expect(t, http.StatusNotFound)
}
