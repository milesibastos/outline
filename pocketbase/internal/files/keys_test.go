package files

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAttachmentKey(t *testing.T) {
	key := AttachmentKey("id", "../../etc/pass#wd?.txt", "user")
	if key != "uploads/user/id/....etcpasswd.txt" {
		t.Fatalf("key = %q", key)
	}
	long := AttachmentKey("id", strings.Repeat("a", 300), "user")
	if len(long) != len("uploads/user/id/")+maximumFileNameLength {
		t.Fatalf("file name not truncated: %d", len(long))
	}
	if got := SanitizeKey("uploads//./../user/id/a b.png"); got != "uploads/user/id/a b.png" {
		t.Fatalf("SanitizeKey = %q", got)
	}

	// Names with nothing left after sanitizing still get a usable key.
	for _, name := range []string{"", "...", "###", "?/"} {
		if key := AttachmentKey("id", name, "user"); key != "uploads/user/id/file" || !validKey(key) {
			t.Errorf("AttachmentKey(%q) = %q", name, key)
		}
	}

	// Truncation never splits a character, and invalid UTF-8 is dropped.
	multibyte := AttachmentKey("id", strings.Repeat("é", 128), "user")
	if !utf8.ValidString(multibyte) || multibyte != "uploads/user/id/"+strings.Repeat("é", maximumFileNameLength/2) {
		t.Fatalf("multibyte key = %q", multibyte)
	}
	if key := AttachmentKey("id", "a\xffb.png", "user"); key != "uploads/user/id/ab.png" {
		t.Fatalf("invalid UTF-8 key = %q", key)
	}
}

func TestKeyChecks(t *testing.T) {
	if !isPublicBucket("avatars/user/id/me.png") || !isPublicBucket("public/a") || isPublicBucket("uploads/user/id/a") {
		t.Fatal("unexpected isPublicBucket result")
	}
	for key, want := range map[string]bool{
		"uploads/u/i/a.png": true, "": false, ".": false, "/abs": false, "a/../b": false,
		"a/./b": false, "a//b": false, "a/": false, `a\b`: false,
	} {
		if validKey(key) != want {
			t.Errorf("validKey(%q) = %v", key, !want)
		}
	}
}

func TestPresets(t *testing.T) {
	c := Config{UploadMaxSize: 10, ImportMaxSize: 20, WorkspaceImportMaxSize: 30, DefaultACL: "private"}
	if c.ACL(PresetAvatar) != "public-read" || c.ACL(PresetDocumentAttachment) != "private" {
		t.Fatal("unexpected ACLs")
	}
	if c.MaxUploadSize(PresetImport) != 20 || c.MaxUploadSize(PresetWorkspaceImport) != 30 ||
		c.MaxUploadSize(PresetEmoji) != emojiMaxFileSize || c.MaxUploadSize(PresetAvatar) != 10 {
		t.Fatal("unexpected limits")
	}
	now := time.Now()
	if !Expiry(PresetDocumentAttachment, now).IsZero() || !Expiry(PresetImport, now).Equal(now.Add(24*time.Hour)) {
		t.Fatal("unexpected expiry")
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("FILE_STORAGE_UPLOAD_MAX_SIZE", "")
	t.Setenv("AWS_S3_UPLOAD_MAX_SIZE", "123")
	t.Setenv("MAXIMUM_IMPORT_SIZE", "456")
	t.Setenv("URL", "https://docs.example.com/")
	c := ConfigFromEnv()
	if c.UploadMaxSize != 123 || c.ImportMaxSize != 456 || c.WorkspaceImportMaxSize != 456 {
		t.Fatalf("unexpected sizes %+v", c)
	}
	if c.URL != "https://docs.example.com" || c.KeyPrefix != "outline" || c.DefaultACL != "private" {
		t.Fatalf("unexpected config %+v", c)
	}
	t.Setenv("FILE_STORAGE_PREFIX", "")
	if ConfigFromEnv().KeyPrefix != "" {
		t.Fatal("an empty FILE_STORAGE_PREFIX should disable the prefix")
	}

	// As in server/env.ts, import limits fall back to
	// FILE_STORAGE_UPLOAD_MAX_SIZE but not to AWS_S3_UPLOAD_MAX_SIZE.
	t.Setenv("MAXIMUM_IMPORT_SIZE", "")
	if c := ConfigFromEnv(); c.UploadMaxSize != 123 || c.ImportMaxSize != 1000000 || c.WorkspaceImportMaxSize != 1000000 {
		t.Fatalf("unexpected sizes %+v", c)
	}
	t.Setenv("FILE_STORAGE_UPLOAD_MAX_SIZE", "789")
	if c := ConfigFromEnv(); c.UploadMaxSize != 789 || c.ImportMaxSize != 789 || c.WorkspaceImportMaxSize != 789 {
		t.Fatalf("unexpected sizes %+v", c)
	}
}

func TestHumanBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 Bytes", 1000: "1000 Bytes", 1024: "1 KB", 1536: "1.5 KB", 26214400: "25 MB"} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

// Ports the getFileNameFromUrl tests of shared/utils/files.test.ts.
func TestFileNameFromURL(t *testing.T) {
	for url, want := range map[string]string{
		"https://example.com/file":                       "file",
		"https://example.com/file.txt":                   "file.txt",
		"https://example.com/file.txt?query=string":      "file.txt",
		"https://example.com/file.txt#hash":              "file.txt",
		"https://example.com/file.txt?query=string#hash": "file.txt",
		"https://example.com/":                           "",
		"https://example.com/My%20Report.pdf":            "My Report.pdf",
		"https://example.com/caf%C3%A9%20menu.png":       "café menu.png",
		"https://example.com/report%20final.pdf?v=2#top": "report final.pdf",
		"https://example.com/100%25.png":                 "100%.png",
	} {
		if got, ok := fileNameFromURL(url); !ok || got != want {
			t.Errorf("fileNameFromURL(%q) = %q, %v; want %q", url, got, ok, want)
		}
	}
	for _, url := range []string{"not a url", "/relative/file.txt", "1http://example.com/a"} {
		if _, ok := fileNameFromURL(url); ok {
			t.Errorf("fileNameFromURL accepted %q", url)
		}
	}
}
