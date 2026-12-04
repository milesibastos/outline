package documents

// This file is documents.import (server/routes/api/documents) with
// DocumentImportTask and documentImporter.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// importRequestTimeout is how long documents.import may take to receive
// the file and import it, as files.create allows uploads: Outline's import
// task has no limit, and PocketBase's five-minute server timeouts would
// end a slow upload or conversion.
const importRequestTimeout = 30 * time.Minute

// importTarget is where an imported document goes.
type importTarget struct {
	collectionID, parentID string
	publish                bool
}

func (h *handlers) importDocument(r *service.Request, b api.Body) error {
	// The multipart middleware: an uploaded file must fit
	// FILE_STORAGE_IMPORT_MAX_SIZE.
	upload, err := h.importUpload(r)
	if err != nil {
		return err
	}

	to := importTarget{publish: readImportPublish(b)}
	if to.collectionID, err = readCollectionID(b); err != nil {
		return err
	}
	if to.parentID, err = b.OptionalUUID("parentDocumentId"); err != nil {
		return err
	}
	attachmentID, err := b.OptionalUUID("attachmentId")
	if err != nil {
		return err
	}
	if to.collectionID == "" && to.parentID == "" {
		return api.ValidationError("body: one of collectionId or parentDocumentId is required")
	}
	if attachmentID == "" && upload == nil {
		return api.ValidationError("one of attachmentId or file is required")
	}

	if to.collectionID, err = authorizeCreate(r, to.collectionID, to.parentID); err != nil {
		return err
	}

	id, err := h.importFile(r, attachmentID, upload, to)
	if err != nil {
		return err
	}
	return respondDocument(r, id, false)
}

// importFile imports the import upload attachmentID, or else the uploaded
// file, returning the document's id. An import upload's file is removed
// before it returns, once imported or not, as DocumentImportTask removes
// it before the request is answered. As on Outline's worker, the import
// goes on when the client goes away, so the upload is not lost to it.
func (h *handlers) importFile(r *service.Request, attachmentID string, upload *multipart.FileHeader, to importTarget) (string, error) {
	ir := *r
	ir.Ctx = context.WithoutCancel(r.Ctx)
	r = &ir

	var file content.ImportFile
	if attachmentID != "" {
		a, err := r.E.App.FindRecordById("attachments", attachmentID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if err != nil || !files.CanManageAttachment(files.ActorFor(r.Actor), a) {
			return "", api.AuthorizationError()
		}

		// The import task deletes the file, so only accept temporary import uploads.
		if a.GetDateTime("expiresAt").IsZero() {
			return "", api.ValidationError("Attachment is not an import upload")
		}

		// The upload's file is removed once imported, or not.
		key := a.GetString("key")
		defer func() {
			if err := h.deps.Storage.Delete(key); err != nil {
				r.E.App.Logger().Warn("Failed to delete import upload", "key", key, "error", err)
			}
		}()
		file = content.ImportFile{FileName: files.AttachmentName(a), MimeType: a.GetString("contentType")}
		file.Data, err = h.deps.Storage.ReadAtMost(r.Ctx, key, content.MaxImportSize)
		if errors.Is(err, files.ErrTooLarge) {
			return "", importTooLarge()
		}
		if err != nil {
			return "", importError(r, err)
		}
	} else {
		// Outline stores the upload for its worker to read back; here the
		// import runs in the request, so the file is read directly.
		if upload.Size > content.MaxImportSize {
			return "", importTooLarge()
		}
		file = content.ImportFile{FileName: upload.Filename, MimeType: upload.Header.Get("Content-Type")}
		var err error
		if file.Data, err = readUpload(upload); err != nil {
			return "", err
		}
	}

	id, err := h.runImport(r, file, to)
	if err != nil {
		return "", importError(r, err)
	}
	return id, nil
}

// readCollectionID reads collectionId: a uuid, or "personal" for the
// actor's personal collection.
func readCollectionID(b api.Body) (string, error) {
	id, err := b.String("collectionId")
	if err != nil || id == PersonalCollectionID {
		return id, err
	}
	return b.OptionalUUID("collectionId")
}

// importUpload is the multipart middleware: the uploaded file of a
// multipart request, which must fit FILE_STORAGE_IMPORT_MAX_SIZE, or nil
// for another request. Outline takes the first file sent, whatever its
// field; the parsed form does not keep that order, so this takes the file
// field, which Outline's clients send, or else the first field by name.
func (h *handlers) importUpload(r *service.Request) (*multipart.FileHeader, error) {
	form := r.E.Request.MultipartForm
	if form == nil {
		return nil, nil
	}
	names := slices.Sorted(maps.Keys(form.File))
	if len(names) == 0 {
		return nil, api.InvalidRequestError("Request must include a file parameter")
	}
	name := names[0]
	if len(form.File["file"]) > 0 {
		name = "file"
	}
	upload := form.File[name][0]
	if maxSize := h.deps.Files.ImportMaxSize; upload.Size > maxSize {
		return nil, api.InvalidRequestError("The selected file was larger than the " + files.HumanBytes(maxSize) + " maximum size")
	}
	return upload, nil
}

func readUpload(upload *multipart.FileHeader) ([]byte, error) {
	f, err := upload.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data := make([]byte, upload.Size)
	_, err = io.ReadFull(f, data)
	return data, err
}

// readImportPublish reads publish as DocumentsImportSchema does: a
// boolean, or else whether it is the string "true", which a multipart form
// sends. Any other value, null included, is false.
func readImportPublish(b api.Body) bool {
	var v any
	if json.Unmarshal(b["publish"], &v) != nil {
		return false
	}
	switch p := v.(type) {
	case bool:
		return p
	case string:
		return p == "true"
	}
	return false
}

// imported is a file converted by documentImporter, ready for
// documentCreator.
type imported struct {
	applied     *content.Updated
	title, icon string
	state       string
	metadata    map[string]any

	// copies are the attachments the file's external images were copied
	// to.
	copies []string
}

// convertImport is documentImporter: it converts the file in the sidecar,
// outside any transaction, copies its external images to attachments, and
// builds the content from the converted text. Unlike Outline, the copies
// are deleted when it fails after them, and the caller discards them when
// the document is not saved, as no document points at them.
func (h *handlers) convertImport(r *service.Request, file content.ImportFile) (im *imported, err error) {
	converted, err := h.deps.Content.ConvertImport(r.Ctx, file)
	if err != nil {
		return nil, err
	}
	doc, copies, err := files.ReplaceImagesWithAttachments(r.Ctx, r.E.App, h.deps.Files, h.deps.Storage, files.ActorFor(r.Actor), converted.Content)
	if err != nil {
		return nil, err
	}
	im = &imported{
		title: converted.Title, icon: converted.Icon, copies: copies,
		metadata: map[string]any{"fileName": file.FileName, "mimeType": file.MimeType},
	}
	defer func() {
		if err != nil {
			im.discard(r)
		}
	}()
	serialized, err := h.deps.Content.SerializeImport(r.Ctx, doc, converted.Title)
	if err != nil {
		return nil, err
	}

	// documentCreator builds the content from the text, and keeps the
	// imported state.
	im.state = serialized.State
	if serialized.Text != "" {
		u := content.Update{Content: content.EmptyDoc, Markdown: serialized.Text, EditMode: content.EditReplace}
		if im.applied, err = h.applyText(r, u); err != nil {
			return nil, err
		}
	}
	return im, nil
}

// discard deletes the copies of the file's images, for a document that was
// not saved.
func (im *imported) discard(r *service.Request) {
	files.DeleteAttachments(r.E.App, r.Actor.TeamID(), im.copies)
}

// fill sets the title and icon that f does not have, as documentCreator
// takes attributes?.title ?? title.
func (im *imported) fill(f *fields) {
	if f.title == nil {
		f.title = &im.title
	}
	if f.icon == nil && im.icon != "" {
		f.icon = &im.icon
	}
}

// runImport is DocumentImportTask.perform with documentImporter and
// documentCreator: it converts the file and creates the document,
// returning its id.
func (h *handlers) runImport(r *service.Request, file content.ImportFile, to importTarget) (id string, err error) {
	im, err := h.convertImport(r, file)
	if err != nil {
		return "", err
	}

	// The copies stay once the document committed, even when an
	// after-commit callback fails the transaction's result.
	var committed bool
	defer func() {
		if err != nil && !committed {
			im.discard(r)
		}
	}()
	var f fields
	im.fill(&f)

	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := newDocument(tx, r, f, im.applied)
		if err != nil {
			return err
		}
		collectionID, err := personalCollection(r, tx, to.collectionID)
		if err != nil {
			return err
		}
		d.Load(map[string]any{
			"outlineCollectionId": collectionID,
			"parentDocumentId":    to.parentID,
			"state":               im.state,
			"sourceMetadata":      im.metadata,
		})

		// documentCreator publishes without an index, which
		// Document.publish defaults to 0: the top of its siblings.
		index := 0
		if d, err = insert(r, tx, d, to.publish, &index); err != nil {
			return err
		}
		id = d.Id
		events.AfterCommit(tx, func() { committed = true })
		return nil
	})
	return id, err
}

type importKey struct{}

// WithImport returns ctx for a documents.create that imports file, as the
// MCP create_document tool does for HTML with DocumentImportTask: the
// document's content, title, icon and state come from the converted file,
// with a sent title or icon taking precedence, and its sourceMetadata
// names the file. A template is authorized but not used. The API's body
// does not take a file, so only callers inside the server set it.
func WithImport(ctx context.Context, file content.ImportFile) context.Context {
	return context.WithValue(ctx, importKey{}, file)
}

// importTooLarge refuses a file larger than the sidecar accepts, before it
// is read and sent there.
func importTooLarge() error {
	return api.InvalidRequestError("The selected file was larger than the " + files.HumanBytes(content.MaxImportSize) + " maximum size")
}

// importError is how DocumentImportTask.scheduleAndWait reports a failed
// import: as an invalid request with its message. Failures that are not
// the import's own, such as the sidecar or storage being unreachable or
// refusing the call (a wrong secret, a route it lacks), or a database
// error, are logged and answered without their details, which would name
// internal hosts and paths.
func importError(r *service.Request, err error) error {
	if se, ok := errors.AsType[*content.Error](err); ok && (se.Status == http.StatusBadRequest || se.Status == http.StatusRequestEntityTooLarge) {
		return api.InvalidRequestError(se.Message)
	}
	if ae, ok := errors.AsType[*api.Error](err); ok {
		return api.InvalidRequestError(ae.Message)
	}
	r.E.App.Logger().Error("Failed to import document", "error", err)
	return api.InvalidRequestError("The file could not be imported")
}
