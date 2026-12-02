package files

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"path"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/filesystem"
	"github.com/pocketbase/pocketbase/tools/list"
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
// content types attachments usually have, where Go's mime package knows
// several.
var commonExtensions = map[string]string{
	"image/jpeg": ".jpeg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp",
	"image/svg+xml": ".svg", "application/pdf": ".pdf", "text/plain": ".txt",
	"video/mp4": ".mp4", "video/quicktime": ".mov", "application/zip": ".zip",
	"text/csv": ".csv", "text/html": ".html", "text/markdown": ".md", "application/json": ".json",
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
}

// NewArchive returns an archive that writes to w and reads attachments
// from storage until ctx is done.
func NewArchive(ctx context.Context, w io.Writer, storage *Storage, logger *slog.Logger) *Archive {
	return &Archive{ctx: ctx, storage: storage, logger: logger, zip: zip.NewWriter(w)}
}

// File adds a file with the content.
func (a *Archive) File(name string, data []byte, modified time.Time) error {
	return a.FileWithComment(name, data, modified, "")
}

// FileWithComment adds a file with the content and a comment, as yazl's
// fileComment option does.
func (a *Archive) FileWithComment(name string, data []byte, modified time.Time, comment string) error {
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
	method := zip.Deflate
	if compressed(rec.GetString("contentType")) {
		method = zip.Store
	}
	w, err := a.zip.CreateHeader(&zip.FileHeader{Name: name, Method: method, Modified: rec.GetDateTime("updatedAt").Time()})
	if err != nil {
		return err
	}
	err = a.storage.Copy(rec.GetString("key"), w)
	if errors.Is(err, filesystem.ErrNotFound) || errors.Is(err, ErrInvalidKey) {
		a.logger.Warn("Attachment is missing from storage", "attachmentId", rec.Id, "teamId", rec.GetString("teamId"))
		return nil
	}
	return err
}

// Close finishes the archive.
func (a *Archive) Close() error { return a.zip.Close() }
