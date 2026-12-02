package documents

// This file is documents.import (server/routes/api/documents) with
// DocumentImportTask and documentImporter.

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime/multipart"
	"slices"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// documentImport is a DocumentImportTask: a file to import as a document.
type documentImport struct {
	// key is the storage key of an import upload, removed once imported;
	// otherwise data holds the file.
	key  string
	data []byte

	fileName, mimeType     string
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

	imp := documentImport{}
	if imp.publish, err = readImportPublish(b); err != nil {
		return err
	}
	if imp.collectionID, err = b.String("collectionId"); err != nil {
		return err
	}
	if imp.collectionID != personalCollectionID {
		if imp.collectionID, err = b.OptionalUUID("collectionId"); err != nil {
			return err
		}
	}
	if imp.parentID, err = b.OptionalUUID("parentDocumentId"); err != nil {
		return err
	}
	attachmentID, err := b.OptionalUUID("attachmentId")
	if err != nil {
		return err
	}
	if imp.collectionID == "" && imp.parentID == "" {
		return api.ValidationError("body: one of collectionId or parentDocumentId is required")
	}
	if attachmentID == "" && upload == nil {
		return api.ValidationError("one of attachmentId or file is required")
	}

	if imp.collectionID, err = authorizeCreate(r, imp.collectionID, imp.parentID); err != nil {
		return err
	}

	if attachmentID != "" {
		a, err := r.E.App.FindRecordById("attachments", attachmentID)
		if err != nil || !files.CanManageAttachment(&files.Actor{ID: r.Actor.ID(), TeamID: r.Actor.TeamID(), IsAdmin: r.Actor.IsAdmin()}, a) {
			return api.AuthorizationError()
		}

		// The import task deletes the file, so only accept temporary import uploads.
		if a.GetDateTime("expiresAt").IsZero() {
			return api.ValidationError("Attachment is not an import upload")
		}
		imp.key, imp.fileName, imp.mimeType = a.GetString("key"), files.AttachmentName(a), a.GetString("contentType")
	} else {
		// Outline stores the upload for its worker to read back; here the
		// import runs in the request, so the file is read directly.
		if imp.data, err = readUpload(upload); err != nil {
			return err
		}
		imp.fileName, imp.mimeType = upload.Filename, upload.Header.Get("Content-Type")
	}

	id, err := h.runImport(r, imp)
	if err != nil {
		return importError(err)
	}
	return respondDocument(r, id, false)
}

// importUpload is the multipart middleware: the uploaded file of a
// multipart request, which must fit FILE_STORAGE_IMPORT_MAX_SIZE, or nil
// for another request.
func (h *handlers) importUpload(r *service.Request) (*multipart.FileHeader, error) {
	form := r.E.Request.MultipartForm
	if form == nil {
		return nil, nil
	}

	// Outline takes the first file, whatever its field.
	var upload *multipart.FileHeader
	if uploads := form.File["file"]; len(uploads) > 0 {
		upload = uploads[0]
	} else {
		for _, field := range slices.Sorted(maps.Keys(form.File)) {
			if len(form.File[field]) > 0 {
				upload = form.File[field][0]
				break
			}
		}
	}
	if upload == nil {
		return nil, api.InvalidRequestError("Request must include a file parameter")
	}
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
	return io.ReadAll(f)
}

// readImportPublish reads publish, which a multipart form sends as the
// string "true".
func readImportPublish(b api.Body) (bool, error) {
	var s string
	if json.Unmarshal(b["publish"], &s) == nil {
		return s == "true", nil
	}
	return b.Bool("publish", false)
}

// runImport is DocumentImportTask.perform with documentImporter and
// documentCreator: it converts the file and creates the document,
// returning its id. An import upload is removed afterwards, imported or
// not.
func (h *handlers) runImport(r *service.Request, imp documentImport) (string, error) {
	if imp.key != "" {
		defer func() {
			if err := h.deps.Storage.Delete(imp.key); err != nil {
				r.E.App.Logger().Warn("Failed to delete import upload", "key", imp.key, "error", err)
			}
		}()
		data, err := h.deps.Storage.Read(imp.key)
		if err != nil {
			return "", err
		}
		imp.data = data
	}

	// The conversion runs outside the transaction.
	converted, err := h.deps.Content.ConvertImport(r.Ctx, content.ImportFile{Data: imp.data, FileName: imp.fileName, MimeType: imp.mimeType})
	if err != nil {
		return "", err
	}
	serialized, err := h.deps.Content.SerializeImport(r.Ctx, converted.Content, converted.Title)
	if err != nil {
		return "", err
	}

	// documentCreator builds the content from the text, and keeps the
	// imported state.
	var applied *content.Updated
	if serialized.Text != "" {
		u := content.Update{Content: content.EmptyDoc, Markdown: serialized.Text, EditMode: content.EditReplace}
		if applied, err = h.applyText(r, u); err != nil {
			return "", err
		}
	}
	f := fields{title: &converted.Title}
	if converted.Icon != "" {
		f.icon = &converted.Icon
	}

	var id string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := newDocument(tx, r, f, applied)
		if err != nil {
			return err
		}
		d.Load(map[string]any{
			"outlineCollectionId": imp.collectionID,
			"parentDocumentId":    imp.parentID,
			"state":               serialized.State,
			"sourceMetadata":      types.JSONMap[any]{"fileName": imp.fileName, "mimeType": imp.mimeType},
		})
		if d, err = insert(r, tx, d, imp.publish, nil); err != nil {
			return err
		}
		id = d.Id
		return nil
	})
	return id, err
}

// importError is how DocumentImportTask.scheduleAndWait reports a failed
// import: any error, as an invalid request with its message.
func importError(err error) error {
	var se *content.Error
	var ae *api.Error
	switch {
	case errors.As(err, &se):
		return api.InvalidRequestError(se.Message)
	case errors.As(err, &ae):
		return api.InvalidRequestError(ae.Message)
	}
	return api.InvalidRequestError(err.Error())
}
