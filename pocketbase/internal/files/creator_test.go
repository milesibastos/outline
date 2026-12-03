package files_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// Ports server/models/helpers/ImageHelper.test.ts (detectType).
func TestDetectImageType(t *testing.T) {
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")

	// check also compares the extension, which names stored OAuth client
	// logos.
	check := func(t *testing.T, want, wantExt string, bodies ...string) {
		t.Helper()
		for _, body := range bodies {
			if got, ext := files.DetectImageType([]byte(body)); got != want || ext != wantExt {
				t.Errorf("DetectImageType(%q) = %q, %q, want %q, %q", body, got, ext, want, wantExt)
			}
		}
	}
	t.Run("should detect raster images from their leading bytes", func(t *testing.T) {
		check(t, "image/png", "png", string(png))
		check(t, "image/jpeg", "jpg", "\xff\xd8\xff\xe0")
		check(t, "image/gif", "gif", "GIF89a...", "GIF87a")
		check(t, "image/webp", "webp", "RIFF\x00\x00\x00\x00WEBPVP8 ")
	})
	t.Run("should not detect SVG or HTML", func(t *testing.T) {
		check(t, "", "", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`, "<html><script>alert(1)</script></html>")
	})
	t.Run("should not detect an empty or truncated buffer", func(t *testing.T) {
		check(t, "", "", "", string(png[:4]))
	})
}

func TestRedirectID(t *testing.T) {
	id := "6f0a3b4e-0c5d-4a9e-8f1b-2c3d4e5f6a7b"
	for url, want := range map[string]string{
		files.RedirectURL(id): id,
		"https://docs.example.com/api/attachments.redirect?id=" + id + "&x=1": id,
		"/api/attachments.redirect?id=" + strings.ToUpper(id):                 id,
		"/api/attachments.redirect?id=" + id + "0":                            "",
		"/api/attachments.redirect?id=" + strings.Repeat("-", 36):             "",
		"/api/attachments.redirect?id=../secret":                              "",
		"https://example.com/avatar.png":                                      "",
	} {
		if got := files.RedirectID(url); got != want {
			t.Errorf("RedirectID(%q) = %q, want %q", url, got, want)
		}
	}
}
