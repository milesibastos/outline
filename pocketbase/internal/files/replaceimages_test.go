package files_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// pixel is a base64 image, which is copied without a download.
const pixel = "data:image/png;base64,iVBORw0KGgo="

// Ports the ProsemirrorHelper.replaceImagesWithAttachments cases of
// server/models/helpers/TextHelper.test.ts.
func TestReplaceImagesWithAttachments(t *testing.T) {
	e := newEnv(t)
	cfg := files.Config{URL: "https://outline.test"}
	actor := &files.Actor{ID: e.owner.Id, TeamID: e.owner.GetString("teamId")}
	replace := func(t *testing.T, doc content.Data) content.Data {
		t.Helper()
		out, _, err := files.ReplaceImagesWithAttachments(context.Background(), e.app, &cfg, e.storage, actor, doc)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	unchanged := func(t *testing.T, doc string) {
		t.Helper()
		if got := replace(t, content.Data(doc)); string(got) != doc {
			t.Fatalf("document changed: %s", got)
		}
	}
	image := func(src, alt string) string {
		return `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"image","attrs":{"src":"` + src + `","alt":"` + alt + `"}}]}]}`
	}

	t.Run("should return the same document when there are no images", func(t *testing.T) {
		unchanged(t, `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"No images here"}]}]}`)
	})
	t.Run("should correctly identify images in a document", func(t *testing.T) {
		got := content.ImageSources(content.Data(image("https://example.com/image.png", "Test image")))
		if want := []content.ImageSource{{URL: "https://example.com/image.png", Name: "Test image"}}; !slices.Equal(got, want) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("should skip images with invalid URLs", func(t *testing.T) {
		unchanged(t, image("not-a-valid-url", "Invalid"))
	})
	t.Run("should skip images with internal URLs", func(t *testing.T) {
		unchanged(t, image("/api/attachments.redirect?id=existing-id", "Internal"))
		unchanged(t, image("https://outline.test/api/attachments.redirect?id=existing-id", "Internal"))
	})
	t.Run("should handle document with multiple node types", func(t *testing.T) {
		doc := `{"type":"doc","content":[` +
			`{"type":"heading","attrs":{"level":1},"content":[{"type":"text","text":"Title"}]},` +
			`{"type":"paragraph","content":[{"type":"text","text":"Some text"}]},` +
			`{"type":"paragraph","content":[{"type":"image","attrs":{"src":"invalid-url","alt":"Image"}}]}]}`
		var got struct{ Content []struct{ Type string } }
		if err := json.Unmarshal(replace(t, content.Data(doc)), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Content) != 3 || got.Content[0].Type != "heading" || got.Content[1].Type != "paragraph" || got.Content[2].Type != "paragraph" {
			t.Fatalf("unexpected structure %+v", got)
		}
	})
	t.Run("points an image at its copy", func(t *testing.T) {
		got := string(replace(t, content.Data(image(pixel, "Pixel"))))
		if !strings.Contains(got, `"src":"/api/attachments.redirect?id=`) {
			t.Fatalf("expected the image copied, got %s", got)
		}
	})
	t.Run("should handle empty document", func(t *testing.T) {
		unchanged(t, `{"type":"doc","content":[{"type":"paragraph","content":[]}]}`)
	})
}

// TextHelper.replaceImagesWithAttachments, which documents.create,
// documents.update and the comments run on the Markdown they are sent.
func TestReplaceMarkdownImages(t *testing.T) {
	e := newEnv(t)
	srv := remote(t)
	cfg := files.Config{URL: "https://outline.test", FetchClient: localClient()}
	actor := &files.Actor{ID: e.owner.Id, TeamID: e.owner.GetString("teamId")}
	replace := func(t *testing.T, markdown string, base64Only bool) string {
		t.Helper()
		out, ids, err := files.ReplaceMarkdownImages(context.Background(), e.app, &cfg, e.storage, &content.Stub{}, actor, markdown, base64Only)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(content.TextAttachmentIDs(out), content.TextAttachmentIDs(markdown)) && len(ids) == 0 {
			t.Fatalf("%q was copied without returning the ids", markdown)
		}
		return out
	}

	t.Run("points every occurrence of a remote image at its copy", func(t *testing.T) {
		image := srv.URL + "/image.png"
		got := replace(t, "![a]("+image+") and again ![b]("+image+")", false)
		if strings.Contains(got, image) || len(content.TextAttachmentIDs(got)) != 2 {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("does not cut short a URL that another starts", func(t *testing.T) {
		// The order of the replacements is random, so a few runs would
		// catch the shorter URL replaced first.
		short, long := srv.URL+"/image.png", srv.URL+"/image.png?v=2"
		for range 8 {
			got := replace(t, "![a]("+short+") ![b]("+long+")", false)
			ids := content.TextAttachmentIDs(got)
			if strings.Contains(got, srv.URL) || strings.Contains(got, "?v=2") || len(ids) != 2 || ids[0] == ids[1] {
				t.Fatalf("got %q", got)
			}
		}
	})
	t.Run("returns the ids of the copies, which DeleteAttachments deletes", func(t *testing.T) {
		before := e.countAttachments()
		_, ids, err := files.ReplaceMarkdownImages(context.Background(), e.app, &cfg, e.storage, &content.Stub{}, actor, "![a]("+pixel+")", false)
		if err != nil || len(ids) != 1 || e.countAttachments() != before+1 {
			t.Fatalf("ids = %v, %v", ids, err)
		}
		files.DeleteAttachments(e.app, actor.TeamID, ids)
		if e.countAttachments() != before {
			t.Fatalf("the copy was not deleted")
		}
	})
	t.Run("leaves internal, invalid and failed images as they are", func(t *testing.T) {
		for _, markdown := range []string{
			"![x](/api/attachments.redirect?id=existing)", "![x](not-a-url)", "![x](" + srv.URL + "/missing.png)", "[a link](" + srv.URL + "/image.png)",
		} {
			if got := replace(t, markdown, false); got != markdown {
				t.Fatalf("%q became %q", markdown, got)
			}
		}
	})
	t.Run("copies only base64 images with base64Only", func(t *testing.T) {
		image := srv.URL + "/image.png"
		got := replace(t, "![a]("+image+") ![b]("+pixel+")", true)
		if !strings.Contains(got, image) || strings.Contains(got, pixel) || len(content.TextAttachmentIDs(got)) != 1 {
			t.Fatalf("got %q", got)
		}

		// documentUpdater matches "data:" as written.
		upper := "![c](DATA:" + strings.TrimPrefix(pixel, "data:") + ") data:"
		if got := replace(t, upper, true); got != upper {
			t.Fatalf("%q became %q", upper, got)
		}
	})
	t.Run("does not parse Markdown without images", func(t *testing.T) {
		out, ids, err := files.ReplaceMarkdownImages(context.Background(), e.app, &cfg, e.storage, nil, actor, "no images", false)
		if err != nil || out != "no images" || ids != nil {
			t.Fatalf("got %q, %v, %v", out, ids, err)
		}
	})
}
