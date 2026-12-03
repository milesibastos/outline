package files

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Bucket is the first segment of an Outline storage key.
type Bucket string

const (
	BucketPublic  Bucket = "public"
	BucketUploads Bucket = "uploads"
	BucketAvatars Bucket = "avatars"
)

// Preset mirrors AttachmentPreset in shared/types/attachments.ts.
type Preset string

const (
	PresetDocumentAttachment Preset = "documentAttachment"
	PresetWorkspaceImport    Preset = "workspaceImport"
	PresetImport             Preset = "import"
	PresetAvatar             Preset = "avatar"
	PresetEmoji              Preset = "emoji"
)

var presets = []Preset{
	PresetDocumentAttachment, PresetWorkspaceImport, PresetImport, PresetAvatar, PresetEmoji,
}

// Content types and limits from shared/validations.ts.
var (
	avatarContentTypes = []string{"image/jpg", "image/jpeg", "image/png"}
	emojiContentTypes  = []string{"image/png", "image/webp", "image/gif", "image/jpeg", "image/jpg"}
)

const (
	emojiMaxFileSize = 1000 * 1000
	// maximumFileNameLength caps file names in new keys, in bytes. The Node
	// server allows 255, but PocketBase's local storage writes through a
	// temporary file named <name>.<16 hex digits>.tmp, which has to fit in
	// the 255 bytes file systems allow.
	maximumFileNameLength = 255 - len(".0123456789abcdef.tmp")
	// defaultFileName names attachments whose name is empty after sanitizing.
	defaultFileName = "file"
)

// ACL returns the ACL for attachments of the preset.
func (c Config) ACL(p Preset) string {
	if p == PresetAvatar {
		return "public-read"
	}
	return c.DefaultACL
}

// MaxUploadSize returns the upload limit in bytes for the preset.
func (c Config) MaxUploadSize(p Preset) int64 {
	switch p {
	case PresetImport:
		return c.ImportMaxSize
	case PresetWorkspaceImport:
		return c.WorkspaceImportMaxSize
	case PresetEmoji:
		return emojiMaxFileSize
	default:
		return c.UploadMaxSize
	}
}

// Expiry returns when attachments of the preset expire, or the zero time.
func Expiry(p Preset, now time.Time) time.Time {
	if p == PresetImport || p == PresetWorkspaceImport {
		return now.Add(24 * time.Hour)
	}
	return time.Time{}
}

// AttachmentKey returns the storage key for a new attachment, matching
// AttachmentHelper.getKey: uploads/<userId>/<id>/<name>.
func AttachmentKey(id, name, userId string) string {
	// Unlike the Node server, the name is sanitized as a single segment first,
	// so a name containing "/" cannot add directories to the key, and a name
	// with nothing left after sanitizing still gets a file name.
	name = sanitizeFileName(truncateUTF8(name, maximumFileNameLength))
	if name == "" {
		name = defaultFileName
	}
	return SanitizeKey(string(BucketUploads) + "/" + userId + "/" + id + "/" + name)
}

// isPublicBucket reports whether key is in a bucket that is readable without
// a session (avatars and public), like AttachmentHelper.parseKey.
func isPublicBucket(key string) bool {
	bucket, _, _ := strings.Cut(key, "/")
	return bucket == string(BucketAvatars) || bucket == string(BucketPublic)
}

// unsafeFileNameChars matches what the sanitize-filename package strips:
// path separators, control characters and characters reserved on Windows.
var unsafeFileNameChars = regexp.MustCompile(`[/\?<>\\:\*\|"\x00-\x1f\x80-\x9f]`)

// SanitizeKey removes empty, "." and ".." directory segments and unsafe
// characters from the file name, matching ValidateKey.sanitize.
func SanitizeKey(key string) string {
	parts := strings.Split(key, "/")
	name := parts[len(parts)-1]
	dirs := slices.DeleteFunc(parts[:len(parts)-1], func(s string) bool {
		return s == "" || s == "." || s == ".."
	})

	return strings.Join(append(dirs, sanitizeFileName(name)), "/")
}

func sanitizeFileName(name string) string {
	// Invalid UTF-8 would be replaced in JSON responses, so the key a client
	// sends back would no longer match the stored one.
	name = strings.ToValidUTF8(name, "")
	name = strings.ReplaceAll(name, "#", "")
	name = unsafeFileNameChars.ReplaceAllString(name, "")
	name = strings.TrimRight(name, ". ")
	if strings.Trim(name, ".") == "" {
		return ""
	}
	return name
}

// truncateUTF8 shortens s to at most n bytes without splitting a character,
// like the truncate-utf8-bytes package sanitize-filename uses.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := 0
	for i := range s {
		if i > n {
			break
		}
		cut = i
	}
	return s[:cut]
}

// validKey reports whether a key can be used to address storage: relative,
// non-empty, without "." or ".." segments or backslashes.
func validKey(key string) bool {
	return fs.ValidPath(key) && key != "." && !strings.Contains(key, "\\")
}

// contentDispositionType returns "inline" for content types that are safe to
// render in the browser, matching BaseStorage.getContentDispositionType.
func contentDispositionType(contentType string) string {
	if strings.HasPrefix(contentType, "audio/") || strings.HasPrefix(contentType, "video/") {
		return "inline"
	}
	switch contentType {
	case "application/pdf", "image/png", "image/jpeg", "image/gif", "image/webp":
		return "inline"
	}
	return "attachment"
}

// unsafeZipNameChars are the characters SerializeFilename encodes. "%" is
// one so that literal percent signs survive deserialization.
var (
	unsafeZipNameChars   = regexp.MustCompile(`[\\/:*?"<>|%]`)
	trailingZipNameChars = regexp.MustCompile(`[. ]+$`)
)

// SerializeFilename is serializeFilename (server/utils/fs.ts): a file name
// for a ZIP, with the characters Windows refuses, and trailing dots and
// spaces, percent-encoded.
func SerializeFilename(text string) string {
	encode := func(s string) string {
		var b strings.Builder
		for _, c := range s {
			fmt.Fprintf(&b, "%%%02X", c)
		}
		return b.String()
	}
	text = unsafeZipNameChars.ReplaceAllStringFunc(text, encode)
	return trailingZipNameChars.ReplaceAllStringFunc(text, encode)
}

// encodedZipNameChars are the encodings DeserializeFilename decodes.
var encodedZipNameChars = regexp.MustCompile(`(?i)%(?:2F|5C|3A|2A|3F|22|3C|3E|7C|2E|20|25)`)

// DeserializeFilename is deserializeFilename: a file name read from a ZIP,
// with the encodings of SerializeFilename decoded.
func DeserializeFilename(text string) string {
	return encodedZipNameChars.ReplaceAllStringFunc(text, func(m string) string {
		b, _ := strconv.ParseUint(m[1:], 16, 8)
		return string(rune(b))
	})
}
