package revisions_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// --- revisions.export (revisions.test.ts) -----------------------------------

var testFiles = files.Config{SecretKey: "secret", URL: "https://outline.test", KeyPrefix: "outline"}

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

// unzip returns the entries of a zip response.
func unzip(t *testing.T, res testutil.Response) map[string]string {
	t.Helper()
	if ct := res.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("expected a zip, got %q: %s", ct, res.Body.String())
	}
	z, err := zip.NewReader(bytes.NewReader(res.Body.Bytes()), int64(res.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, file := range z.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		out[file.Name] = string(b)
	}
	return out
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
	entries := unzip(t, res)
	if got := slices.Sorted(maps.Keys(entries)); !slices.Equal(got, []string{location, "export-test.md"}) {
		t.Fatalf("unexpected entries %v", got)
	}
	md := entries["export-test.md"]
	if entries[location] != "image-data" || !strings.Contains(md, location) || strings.Contains(md, files.RedirectURL(imageID)) {
		t.Fatalf("unexpected entries %v", entries)
	}

	// HTML inlines no images in a revision export: they go into the zip.
	res = f.export(t, f.member, "text/html", rev.Id).Expect(t, http.StatusOK)
	if got := slices.Sorted(maps.Keys(unzip(t, res))); !slices.Equal(got, []string{location, "export-test.html"}) {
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
	entries := unzip(t, res)
	want := []string{bundle + "/assets/photo.png", bundle + "/info.json", bundle + "/text.markdown"}
	if got := slices.Sorted(maps.Keys(entries)); !slices.Equal(got, want) {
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
	if info["type"] != "net.daringfireball.markdown" || !strings.HasSuffix(info["sourceURL"].(string), "/history/"+rev.Id) {
		t.Fatalf("unexpected info %v", info)
	}

	// should stream a textpack when TextBundle is requested for a revision
	// with no attachments
	doc := f.doc(t, f.open, f.member)
	f.save(t, doc, map[string]any{"title": "Plain Export"})
	plain := f.revision(t, doc, f.member, nil)
	entries = unzip(t, f.export(t, f.member, "application/x-textbundle", plain.Id).Expect(t, http.StatusOK))
	if got := slices.Sorted(maps.Keys(entries)); !slices.Equal(got, []string{"plain-export.textbundle/info.json", "plain-export.textbundle/text.markdown"}) {
		t.Fatalf("unexpected entries %v", got)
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

	// A missing revision, or a revision of a deleted document, is not found.
	f.export(t, f.admin, "", "0b4f1c1e-0000-4000-8000-00000000dead").Expect(t, http.StatusNotFound)
	f.save(t, doc, map[string]any{"deletedAt": types.NowDateTime(), "deletedById": f.admin.Id})
	f.export(t, f.admin, "", rev.Id).Expect(t, http.StatusNotFound)
}
