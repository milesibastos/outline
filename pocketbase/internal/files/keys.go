package files

import (
	"path"
	"regexp"
	"slices"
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
	emojiMaxFileSize      = 1000 * 1000
	maximumFileNameLength = 255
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
	if len(name) > maximumFileNameLength {
		name = name[:maximumFileNameLength]
	}
	// Unlike the Node server, the name is sanitized as a single segment first,
	// so a name containing "/" cannot add directories to the key.
	return SanitizeKey(string(BucketUploads) + "/" + userId + "/" + id + "/" + sanitizeFileName(name))
}

// ParsedKey is the result of ParseKey.
type ParsedKey struct {
	Bucket         string
	UserID         string
	ID             string
	FileName       string
	IsPublicBucket bool
}

// ParseKey splits a key into its parts, matching AttachmentHelper.parseKey.
func ParseKey(key string) ParsedKey {
	parts := strings.Split(key, "/")
	p := ParsedKey{Bucket: parts[0]}
	if len(parts) > 1 {
		p.UserID = parts[1]
	}
	if len(parts) > 2 {
		p.ID = parts[2]
	}
	if len(parts) > 3 {
		p.FileName = parts[len(parts)-1]
	}
	p.IsPublicBucket = p.Bucket == string(BucketAvatars) || p.Bucket == string(BucketPublic)
	return p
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
	name = strings.ReplaceAll(name, "#", "")
	name = unsafeFileNameChars.ReplaceAllString(name, "")
	name = strings.TrimRight(name, ". ")
	if strings.Trim(name, ".") == "" {
		return ""
	}
	return name
}

// validKey reports whether a key can be used to address storage: relative,
// non-empty and without "." or ".." segments.
func validKey(key string) bool {
	if key == "" || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") {
		return false
	}
	for _, part := range strings.Split(key, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return path.Clean(key) == key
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
