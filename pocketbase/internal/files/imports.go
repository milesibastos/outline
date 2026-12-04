package files

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// ImportAttachment is an attachment that an import creates.
type ImportAttachment struct {
	// ID is chosen by the import, so that the imported content can link the
	// attachment before it exists.
	ID          string
	Name        string
	ContentType string

	// DocumentID is the external id of the page that links the attachment,
	// until the import saves the page as a document.
	DocumentID string

	// Content is the file. An attachment without content is a placeholder,
	// which Imports.Upload fills.
	Content []byte
}

// Imports creates the attachments of imports.
type Imports struct{ h *handlers }

// NewImports returns the attachment store of imports, with the defaults of
// cfg filled in.
func NewImports(app core.App, cfg *Config, storage *Storage) *Imports {
	h := &handlers{app: app, cfg: *cfg, storage: storage}
	h.cfg.WithDefaults()

	// Downloads are limited by ImportTimeout, which Upload sets on their
	// context, rather than by the client's own limit for createFromUrl.
	client := *h.cfg.FetchClient
	client.Timeout = 0
	h.cfg.FetchClient = &client
	return &Imports{h: h}
}

// Create saves a document attachment of actor: a file of an import, as
// attachmentCreator does with a buffer, or a placeholder for a remote file,
// as APIImportTask.uploadAttachments does. An attachment of actor's team
// that already has the id is returned as it is, so an import that runs
// again goes on.
func (im *Imports) Create(actor *Actor, a ImportAttachment) (*core.Record, error) {
	existing, err := im.h.app.FindFirstRecordByFilter(attachmentsCollection, "id = {:id} && teamId = {:team}",
		dbx.Params{"id": a.ID, "team": actor.TeamID})
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	contentType := cmp.Or(a.ContentType, defaultContentType)
	key := AttachmentKey(a.ID, a.Name, actor.ID)
	if a.Content != nil {
		if err := im.h.storage.StoreReader(key, bytes.NewReader(a.Content), contentType); err != nil {
			return nil, err
		}
	}
	return im.h.saveAttachment(actor, newAttachment{
		ID: a.ID, Key: key, Preset: PresetDocumentAttachment, ContentType: contentType,
		DocumentID: a.DocumentID, Size: int64(len(a.Content)),
	})
}

// Upload is an item of UploadAttachmentsForImportTask: it fills the
// placeholder attachment id with the file at rawURL, within ImportTimeout.
// An attachment that has a size already is left as it is. As in
// storeFromUrl, a file that cannot be downloaded or stored is logged, and
// the placeholder stays empty.
func (im *Imports) Upload(ctx context.Context, id, rawURL string) error {
	rec, err := im.h.app.FindRecordById(attachmentsCollection, id)
	if err != nil {
		return err
	}
	if rec.GetInt("size") != 0 {
		return nil
	}
	uploadCtx, cancel := context.WithTimeout(ctx, im.h.cfg.ImportTimeout)
	defer cancel()
	if err := im.h.uploadFromURL(uploadCtx, rec, rawURL, im.h.cfg.MaxUploadSize(PresetDocumentAttachment)); err != nil {
		// A job stopped with the server fails, so that it runs again.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		im.h.app.Logger().Warn("Error fetching URL to upload", "url", loggedURL(rawURL), "id", id, "error", err)
	}
	return nil
}
