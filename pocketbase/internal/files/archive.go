package files

import (
	"archive/zip"
	"compress/flate"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"mime"
	"path"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
)

// This file holds what exports share: finding a document's attachments and
// writing them into a zip archive.

// FindAttachments returns the team's attachments with the ids, which may
// repeat.
func FindAttachments(app core.App, teamID string, ids []string) ([]*core.Record, error) {
	ids = list.ToUniqueStringSlice(ids)
	if len(ids) == 0 {
		return nil, nil
	}
	var recs []*core.Record
	err := app.RecordQuery(attachmentsCollection).
		AndWhere(dbx.HashExp{"teamId": teamID}).
		AndWhere(dbx.In("id", list.ToInterfaceSlice(ids)...)).
		OrderBy("createdAt", "id").
		All(&recs)
	return recs, err
}

// AttachmentName is Attachment.name: the last segment of its key.
func AttachmentName(rec *core.Record) string {
	return path.Base(rec.GetString("key"))
}

// commonExtensions are the extensions the mime-types package gives the
// content types attachments usually have. Go's mime package sorts the
// extensions it knows, and reads more from the host's mime.types, so it
// would give .xla for an Excel file and nothing on a host without one.
var commonExtensions = map[string]string{
	"image/jpeg": ".jpeg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp",
	"image/svg+xml": ".svg", "application/pdf": ".pdf", "text/plain": ".txt",
	"video/mp4": ".mp4", "video/quicktime": ".mov", "application/zip": ".zip",
	"text/csv": ".csv", "text/html": ".html", "text/markdown": ".md", "application/json": ".json",

	// The first extension of each type in mime-db.
	"image/bmp": ".bmp", "image/tiff": ".tif", "image/heic": ".heic", "image/heif": ".heif",
	"image/avif": ".avif", "image/x-icon": ".ico", "image/vnd.microsoft.icon": ".ico",
	"image/vnd.adobe.photoshop": ".psd", "application/postscript": ".ai",
	"text/css": ".css", "text/xml": ".xml", "application/xml": ".xml", "text/calendar": ".ics",
	"text/tab-separated-values": ".tsv", "application/xhtml+xml": ".xhtml",
	"application/javascript": ".js", "application/x-sh": ".sh",
	"application/octet-stream": ".bin", "application/gzip": ".gz", "application/x-tar": ".tar",
	"application/x-bzip2": ".bz2", "application/x-xz": ".xz", "application/x-7z-compressed": ".7z",
	"application/vnd.rar": ".rar", "application/x-rar-compressed": ".rar",
	"application/msword": ".doc", "application/vnd.ms-excel": ".xls", "application/vnd.ms-powerpoint": ".ppt",
	"application/vnd.apple.pages": ".pages", "application/vnd.apple.numbers": ".numbers",
	"application/vnd.apple.keynote": ".key", "application/rtf": ".rtf", "text/rtf": ".rtf",
	"application/epub+zip": ".epub", "audio/mpeg": ".mpga", "audio/mp4": ".m4a", "audio/x-m4a": ".m4a",
	"audio/wav": ".wav", "audio/x-wav": ".wav", "audio/wave": ".wav", "audio/ogg": ".oga",
	"audio/webm": ".weba", "audio/x-aac": ".aac", "audio/x-flac": ".flac",
	"video/webm": ".webm", "video/mpeg": ".mpeg", "video/ogg": ".ogv", "video/x-msvideo": ".avi",
	"video/x-matroska": ".mkv",

	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   ".docx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         ".xlsx",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": ".pptx",
	"application/vnd.oasis.opendocument.text":                                   ".odt",
	"application/vnd.oasis.opendocument.spreadsheet":                            ".ods",
	"application/vnd.oasis.opendocument.presentation":                           ".odp",
}

// Extension is mime.extension: the extension of a content type, with its
// dot, or "" when it has none.
func Extension(contentType string) string {
	t, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	if ext, ok := commonExtensions[t]; ok {
		return ext
	}
	if exts, _ := mime.ExtensionsByType(t); len(exts) > 0 {
		return exts[0]
	}
	return ""
}

// contentTypeOverrides are the content types mime-types gives the
// extensions that several types of commonExtensions share, the extensions
// whose type in commonExtensions is not the one mime-types prefers (.js,
// .aac), and other common extensions.
var contentTypeOverrides = map[string]string{
	".xml": "application/xml", ".ico": "image/vnd.microsoft.icon", ".m4a": "audio/mp4",
	".wav": "audio/wav", ".rar": "application/vnd.rar", ".rtf": "application/rtf",
	".jpg": "image/jpeg", ".jpe": "image/jpeg", ".tiff": "image/tiff", ".htm": "text/html",
	".markdown": "text/markdown", ".mp3": "audio/mpeg", ".mpg": "video/mpeg", ".ogg": "audio/ogg",
	".js": "text/javascript", ".aac": "audio/aac",
}

// contentTypes is the content type of each extension: commonExtensions
// inverted, with contentTypeOverrides.
var contentTypes = func() map[string]string {
	out := maps.Clone(contentTypeOverrides)
	for t, ext := range commonExtensions {
		if _, ok := contentTypeOverrides[ext]; !ok {
			out[ext] = t
		}
	}
	return out
}()

// ContentTypeByName is mime.lookup on a file name: the content type of its
// extension, or "application/octet-stream" when it has no known one.
func ContentTypeByName(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t, ok := contentTypes[ext]; ok {
		return t
	}
	if t, _, err := mime.ParseMediaType(mime.TypeByExtension(ext)); err == nil {
		return t
	}
	return "application/octet-stream"
}

// compressed reports whether files of the content type are compressed
// already, so that deflating them again gains nothing.
func compressed(contentType string) bool {
	t, _, _ := mime.ParseMediaType(contentType)
	switch {
	case t == "image/svg+xml":
		return false
	case strings.HasPrefix(t, "image/"), strings.HasPrefix(t, "video/"), strings.HasPrefix(t, "audio/"):
		return true
	}
	return t == "application/zip" || t == "application/pdf"
}

// Archive writes a zip archive of files and attachments to a writer.
type Archive struct {
	ctx     context.Context
	storage *Storage
	logger  *slog.Logger
	zip     *zip.Writer

	// level is the deflate level of the entry being added.
	level int
}

// NewArchive returns an archive that writes to w and reads attachments
// from storage until ctx is done.
func NewArchive(ctx context.Context, w io.Writer, storage *Storage, logger *slog.Logger) *Archive {
	a := &Archive{ctx: ctx, storage: storage, logger: logger, zip: zip.NewWriter(w), level: flate.DefaultCompression}

	// Every entry is deflated, as entries are streamed with a data
	// descriptor and streaming readers only accept one on deflated entries.
	// Files that are compressed already are written as stored blocks.
	a.zip.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, a.level)
	})
	return a
}

// File adds a file with the content.
func (a *Archive) File(name string, data []byte, modified time.Time) error {
	return a.FileWithComment(name, data, modified, "")
}

// FileWithComment adds a file with the content and a comment, as yazl's
// fileComment option does.
func (a *Archive) FileWithComment(name string, data []byte, modified time.Time, comment string) error {
	a.level = flate.DefaultCompression
	w, err := a.zip.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modified, Comment: comment})
	if err == nil {
		_, err = w.Write(data)
	}
	return err
}

// Attachment adds the attachment's file under name. It is empty when the
// file is missing from storage, as in AttachmentHelper.addToArchive.
func (a *Archive) Attachment(rec *core.Record, name string) error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	a.level = flate.DefaultCompression
	if compressed(rec.GetString("contentType")) {
		a.level = flate.NoCompression
	}
	w, err := a.zip.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: rec.GetDateTime("updatedAt").Time()})
	if err != nil {
		return err
	}
	err = a.storage.CopyContext(a.ctx, rec.GetString("key"), w)
	if errors.Is(err, filesystem.ErrNotFound) || errors.Is(err, ErrInvalidKey) {
		a.logger.Warn("Attachment is missing from storage", "attachmentId", rec.Id, "teamId", rec.GetString("teamId"))
		return nil
	}
	return err
}

// Close finishes the archive.
func (a *Archive) Close() error { return a.zip.Close() }
