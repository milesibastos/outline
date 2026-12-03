package files_test

import (
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

func TestDetectImageType(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"\x89PNG\r\n\x1a\n", "png"},
		{"\xff\xd8\xff\xe0", "jpg"},
		{"GIF87a", "gif"},
		{"GIF89a", "gif"},
		{"RIFF\x00\x00\x00\x00WEBPVP8 ", "webp"},
		{"<svg></svg>", ""},
		{"", ""},
	} {
		if _, ext := files.DetectImageType([]byte(tc.body)); ext != tc.want {
			t.Errorf("DetectImageType(%q) = %q, want %q", tc.body, ext, tc.want)
		}
	}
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
