package files

import (
	"math"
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
		if got := HumanBytes(n); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

// Extension gives mime-db's first extension for common types, whatever the
// host's mime.types holds.
func TestExtension(t *testing.T) {
	for contentType, want := range map[string]string{
		"image/png":                     ".png",
		"IMAGE/PNG; charset=binary":     ".png",
		"application/vnd.ms-excel":      ".xls",
		"application/vnd.ms-powerpoint": ".ppt",
		"application/x-tar":             ".tar",
		"application/octet-stream":      ".bin",
		"audio/mp4":                     ".m4a",
		"":                              "",
	} {
		if got := Extension(contentType); got != want {
			t.Errorf("Extension(%q) = %q, want %q", contentType, got, want)
		}
	}
}

// Ports server/utils/fs.test.ts (stringByteLength is len in Go).
func TestSerializeFilename(t *testing.T) {
	// cases holds input and expected output pairs.
	check := func(name string, fn func(string) string, cases ...string) {
		t.Run(name, func(t *testing.T) {
			if len(cases)%2 != 0 {
				t.Fatalf("%d cases: want input and expected output pairs", len(cases))
			}
			for i := 0; i < len(cases); i += 2 {
				if got := fn(cases[i]); got != cases[i+1] {
					t.Errorf("%q: got %q, want %q", cases[i], got, cases[i+1])
				}
			}
		})
	}
	roundTrip := func(s string) string { return DeserializeFilename(SerializeFilename(s)) }

	check("should serialize forward slashes", SerializeFilename, "/", "%2F", "this / and / this", "this %2F and %2F this")
	check("should serialize back slashes", SerializeFilename, `\`, "%5C", `this \ and \ this`, "this %5C and %5C this")
	check("should serialize Windows-invalid filename characters", SerializeFilename,
		`this: * ? " < > | that`, "this%3A %2A %3F %22 %3C %3E %7C that",
		"a/b:c*d?.png", "a%2Fb%3Ac%2Ad%3F.png", `q"<>|\.txt`, "q%22%3C%3E%7C%5C.txt",
		"100% done", "100%25 done", "notes.pdf", "notes.pdf")
	check("should serialize trailing Windows-invalid filename characters", SerializeFilename,
		"file.", "file%2E", "file ", "file%20", "file. ", "file%2E%20", "trailing. . ", "trailing%2E%20%2E%20")
	check("should deserialize forward slashes", DeserializeFilename, "%2F", "/", "this %2F and %2F this", "this / and / this")
	check("should deserialize back slashes", DeserializeFilename, "%5C", `\`, "this %5C and %5C this", `this \ and \ this`)
	check("should deserialize Windows-invalid filename characters", DeserializeFilename,
		"%3A %2A %3F %22 %3C %3E %7C", `: * ? " < > |`, "a%2fb%41", "a/b%41")
	check("should deserialize trailing Windows-invalid filename characters", DeserializeFilename,
		"file%2E", "file.", "file%20", "file ", "file%2E%20", "file. ")
	check("should round trip names that contain percent-encoded sequences", roundTrip,
		"Use %20 for spaces", "Use %20 for spaces", "50%2F50 split", "50%2F50 split", "100%", "100%",
		"%252F", "%252F", "100% done.", "100% done.")
	check("should round trip names that contain Windows-invalid characters", roundTrip,
		"a/b: c?", "a/b: c?", `q"<>|\.txt. `, `q"<>|\.txt. `, "plain", "plain")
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
		"https://example.com/bad%name.txt":               "bad%name.txt",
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

func TestStoredContentType(t *testing.T) {
	for declared, want := range map[string]string{
		"image/png":                 "image/png",
		"IMAGE/PNG":                 "image/png",
		"image/png; charset=binary": "image/png; charset=binary",
		"image/png; charset=":       "image/png",
		"text/html;;charset=utf-8":  "text/html",
		"image/png; name=" + strings.Repeat("a", 300): "image/png",
		"":            defaultContentType,
		"not a type!": defaultContentType,
	} {
		if got := storedContentType(declared); got != want {
			t.Errorf("storedContentType(%q) = %q, want %q", declared, got, want)
		}
	}
}

func TestReadAtMost(t *testing.T) {
	for _, c := range []struct {
		maxSize int64
		ok      bool
	}{{4, false}, {5, true}, {math.MaxInt64, true}} {
		got, err := readAtMost(strings.NewReader("hello"), c.maxSize)
		if (c.ok && (err != nil || string(got) != "hello")) || (!c.ok && err == nil) {
			t.Errorf("readAtMost(%d) = %q, %v", c.maxSize, got, err)
		}
	}
}

func TestLoggedURL(t *testing.T) {
	data := "data:image/png;base64," + strings.Repeat("A", 10000)
	if got := loggedURL(data); got != "data:image/png;base64,… (10022 bytes)" {
		t.Errorf("loggedURL(data URL) = %q", got)
	}
	long := "https://example.com/" + strings.Repeat("a", 5000)
	if got := loggedURL(long); len(got) > maxLoggedURLLength+len("…") || !strings.HasPrefix(long, strings.TrimSuffix(got, "…")) {
		t.Errorf("loggedURL(long URL) = %q", got)
	}
	if got := loggedURL("https://example.com/a.png"); got != "https://example.com/a.png" {
		t.Errorf("loggedURL(short URL) = %q", got)
	}
}

func TestEscapeStrayPercents(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.com/a.png":        "https://example.com/a.png",
		"https://example.com/a%20b.png":    "https://example.com/a%20b.png",
		"https://example.com/bad%name":     "https://example.com/bad%25name",
		"https://example.com/100%":         "https://example.com/100%25",
		"https://example.com/1%2":          "https://example.com/1%252",
		"https://example.com/?q=50%&r=%41": "https://example.com/?q=50%25&r=%41",
	} {
		if got := escapeStrayPercents(in); got != want {
			t.Errorf("escapeStrayPercents(%q) = %q, want %q", in, got, want)
		}
	}
}

// Downloadable is APIImportTask.isDownloadableUrl: archive
// paths and the server's own links are not downloaded.
func TestDownloadable(t *testing.T) {
	const base = "https://outline.test"
	for link, want := range map[string]bool{
		"https://example.com/a.png":                          true,
		"http://example.com/a%zz.png":                        true,
		"data:image/png;base64,iVBORw0KGgo=":                 true,
		"data:image/png,raw":                                 false,
		"images/a.png":                                       false,
		"/api/attachments.redirect?id=x":                     false,
		"https://outline.test/api/attachments.redirect?id=x": false,
		"https://outline.test/images/a%zz.png":               false,
		"mailto:someone@example.com":                         false,
		"":                                                   false,
	} {
		if got := Downloadable(base, link); got != want {
			t.Errorf("Downloadable(%q) = %v, want %v", link, got, want)
		}
	}
}

func TestContentTypeByName(t *testing.T) {
	for name, want := range map[string]string{
		"pic.PNG": "image/png", "photo.jpg": "image/jpeg", "doc.pdf": "application/pdf",
		"notes.md": "text/markdown", "data.xml": "application/xml", "noext": "application/octet-stream",
		"weird.zzzz": "application/octet-stream",
	} {
		if got := ContentTypeByName(name); got != want {
			t.Errorf("ContentTypeByName(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestSharedExtensionsHaveOverrides keeps ContentTypeByName from depending
// on map order: an extension of several content types needs an override.
func TestSharedExtensionsHaveOverrides(t *testing.T) {
	types := map[string][]string{}
	for typ, ext := range commonExtensions {
		types[ext] = append(types[ext], typ)
	}
	for ext, ts := range types {
		if _, ok := contentTypeOverrides[ext]; len(ts) > 1 && !ok {
			t.Errorf("%s is the extension of %v, add it to contentTypeOverrides", ext, ts)
		}
	}
}
