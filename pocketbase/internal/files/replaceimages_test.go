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
		got := string(replace(t, content.Data(image("data:image/png;base64,iVBORw0KGgo=", "Pixel"))))
		if !strings.Contains(got, `"src":"/api/attachments.redirect?id=`) {
			t.Fatalf("expected the image copied, got %s", got)
		}
	})
	t.Run("should handle empty document", func(t *testing.T) {
		unchanged(t, `{"type":"doc","content":[{"type":"paragraph","content":[]}]}`)
	})
}
