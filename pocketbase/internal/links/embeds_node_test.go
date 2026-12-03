package links_test

import (
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/links"
)

// TestConvertBareURLsToEmbedMarkdown ports the convertBareUrlsToEmbedMarkdown
// cases of server/utils/embeds.test.ts.
func TestConvertBareURLsToEmbedMarkdown(t *testing.T) {
	link := func(url string) string { return "[" + url + "](" + url + ")" }
	const (
		youtube = "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
		vimeo   = "https://vimeo.com/987654321"
	)
	for _, c := range []struct{ name, in, want string }{
		{"should convert bare YouTube URL to embed format", youtube, link(youtube)},
		{"should convert bare Vimeo URL to embed format", "https://vimeo.com/123456789", link("https://vimeo.com/123456789")},
		{"should convert bare youtu.be URL to embed format", "https://youtu.be/dQw4w9WgXcQ", link("https://youtu.be/dQw4w9WgXcQ")},
		{"should not convert URLs that do not match embed patterns", "https://example.com/some-page", "https://example.com/some-page"},
		{"should not convert URLs that are already in markdown link format", link("https://www.example.com/embed"), link("https://www.example.com/embed")},
		{"should not convert URLs that have link text", "[Watch this video](https://www.example.com/embed)", "[Watch this video](https://www.example.com/embed)"},
		{"should not convert URLs that are part of other text on the same line", "Check out https://www.example.com/embed video", "Check out https://www.example.com/embed video"},
		{"should handle multiple lines with mixed content",
			strings.Join([]string{"Here is some text.", youtube, "And some more text.", "https://example.com/not-an-embed", vimeo}, "\n\n"),
			strings.Join([]string{"Here is some text.", link(youtube), "And some more text.", "https://example.com/not-an-embed", link(vimeo)}, "\n\n")},
		{"should preserve leading whitespace", "  " + youtube, "  " + link(youtube)},
		{"should handle empty string", "", ""},
		{"should handle text with no URLs", "This is just regular text with no URLs.", "This is just regular text with no URLs."},
		{"should convert Spotify URLs", "https://open.spotify.com/track/4cOdK2wGLETKBW3PvgPWqT", link("https://open.spotify.com/track/4cOdK2wGLETKBW3PvgPWqT")},
		{"should convert Loom URLs", "https://www.loom.com/share/abc123def456", link("https://www.loom.com/share/abc123def456")},
		{"should convert Figma URLs", "https://www.figma.com/file/abcdefghij1234567890AB/Design-File", link("https://www.figma.com/file/abcdefghij1234567890AB/Design-File")},
		{"should handle trailing whitespace on lines", youtube + "   ", link(youtube)},
		{"should not convert URLs with text before them", "Video: " + youtube, "Video: " + youtube},
		{"should not convert URLs inside fenced code blocks",
			"```\n" + youtube + "\n```\n\n~~~~ text\nhttps://vimeo.com/123456789\n~~~\n~~~~\n\n" + vimeo,
			"```\n" + youtube + "\n```\n\n~~~~ text\nhttps://vimeo.com/123456789\n~~~\n~~~~\n\n" + link(vimeo)},
		{"should not convert URLs inside fenced code blocks in list items",
			"- Item\n\n  ```\n  " + youtube + "\n  ```",
			"- Item\n\n  ```\n  " + youtube + "\n  ```"},
		{"should not convert URLs inside unclosed fenced code blocks", "```js\n" + youtube, "```js\n" + youtube},
		{"should not convert URLs inside indented code blocks",
			"Some code:\n\n    " + youtube + "\n\n\thttps://vimeo.com/123456789",
			"Some code:\n\n    " + youtube + "\n\n\thttps://vimeo.com/123456789"},
		{"should convert indented URLs that continue a paragraph or list item",
			"Text\n    " + youtube + "\n\n1. Item\n\n    https://vimeo.com/123456789",
			"Text\n    " + link(youtube) + "\n\n1. Item\n\n    " + link("https://vimeo.com/123456789")},
		{"should not convert URLs inside indented code blocks after a list, heading or thematic break",
			"- Item\n\n```\ncode\n```\n\n    " + youtube + "\n\n# Heading\n    https://vimeo.com/123456789\n\n* * *\n\n    " + vimeo,
			"- Item\n\n```\ncode\n```\n\n    " + youtube + "\n\n# Heading\n    https://vimeo.com/123456789\n\n* * *\n\n    " + vimeo},
		{"should not convert URLs inside code blocks in list items",
			"- Item\n\n      " + youtube + "\n\n- ```\n  https://vimeo.com/123456789\n  ```",
			"- Item\n\n      " + youtube + "\n\n- ```\n  https://vimeo.com/123456789\n  ```"},
		{"should convert URLs after fences that do not open or close code blocks",
			"Text\n    ```\n\n" + youtube + "\n\n- Item\n  ```\n  code\n- Next\n\nhttps://vimeo.com/123456789\n\n```\n    ```\n" + vimeo + "\n```\n\nhttps://youtu.be/dQw4w9WgXcQ",
			"Text\n    ```\n\n" + link(youtube) + "\n\n- Item\n  ```\n  code\n- Next\n\n" + link("https://vimeo.com/123456789") + "\n\n```\n    ```\n" + vimeo + "\n```\n\n" + link("https://youtu.be/dQw4w9WgXcQ")},

		// Go only: lines are trimmed as JavaScript trims, so a BOM is space and
		// U+0085 is not.
		{"ends a fence line at JavaScript whitespace", "```\r\n" + youtube + "\r\n```\r\n" + youtube, "```\r\n" + youtube + "\r\n```\r\n" + link(youtube)},
		{"trims JavaScript whitespace", "\ufeff" + youtube + "\n" + youtube + "\u0085", "\ufeff" + link(youtube) + "\n" + youtube + "\u0085"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := links.ConvertBareEmbedURLs(c.in); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}
