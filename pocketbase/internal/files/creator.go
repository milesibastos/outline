package files

import (
	"bytes"
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// FromURL is an attachment to create from the file at a URL.
type FromURL struct {
	// Name is the file name in the attachment's key.
	Name string
	// URL is a remote or data: URL.
	URL string
	// Preset sets the attachment's ACL and size limit. Avatars only accept
	// images.
	Preset Preset
	// Header is sent with the download, such as the Authorization header of
	// a provider that requires one (attachmentCreator's fetchOptions).
	Header http.Header
}

// CreateFromURL is attachmentCreator with a url, for background tasks: it
// downloads the file, stores it and saves an attachment owned by actor for
// it. As in storeFromUrl, a URL of this server, a failed or empty download,
// a file over the preset's size limit, a failed store and, for avatars, a
// file that is not a PNG, JPEG, GIF or WebP image are logged and return a
// nil attachment with no error. Unlike attachments.createFromUrl, the record
// is saved only once the file is stored.
func CreateFromURL(ctx context.Context, app core.App, cfg Config, storage *Storage, actor *Actor, in FromURL) (*core.Record, error) {
	cfg.WithDefaults()
	h := &handlers{app: app, cfg: cfg, storage: storage}
	log := app.Logger().With("url", loggedURL(in.URL))
	if urls.IsInternal(cfg.URL, escapeStrayPercents(in.URL)) {
		return nil, nil
	}
	content, contentType, err := h.download(ctx, in.URL, cfg.MaxUploadSize(in.Preset), in.Header)
	if err != nil {
		log.Warn("Error fetching URL to upload", "error", err)
		return nil, nil
	}
	if len(content) == 0 {
		return nil, nil
	}
	if in.Preset == PresetAvatar {
		if contentType, _ = DetectImageType(content); contentType == "" {
			log.Info("URL to upload is not a supported image")
			return nil, nil
		}
	} else {
		contentType = storedContentType(contentType)
	}

	id := uuid.NewString()
	key := AttachmentKey(id, in.Name, actor.ID)
	if err := storage.StoreReader(key, bytes.NewReader(content), contentType); err != nil {
		log.Error("Error uploading to file storage from URL", "key", key, "error", err)
		return nil, nil
	}
	return h.saveAttachment(actor, newAttachment{
		ID: id, Key: key, Preset: in.Preset, ContentType: contentType, Size: int64(len(content)),
	})
}

// DetectImageType is ImageHelper.detectType: the content type and file
// extension of a PNG, JPEG, GIF or WebP image, or empty strings.
func DetectImageType(body []byte) (contentType, extension string) {
	switch {
	case bytes.HasPrefix(body, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", "png"
	case bytes.HasPrefix(body, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg", "jpg"
	case bytes.HasPrefix(body, []byte("GIF87a")), bytes.HasPrefix(body, []byte("GIF89a")):
		return "image/gif", "gif"
	case len(body) >= 12 && string(body[:4]) == "RIFF" && string(body[8:12]) == "WEBP":
		return "image/webp", "webp"
	}
	return "", ""
}
