package files

import (
	"bytes"
	"net/http"

	"github.com/google/uuid"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Creator creates attachments outside a request, as attachmentCreator does
// for the server's tasks.
type Creator struct{ h *handlers }

// NewCreator returns a Creator that stores files in storage.
func NewCreator(app core.App, cfg Config, storage *Storage) *Creator {
	cfg.withDefaults()
	return &Creator{h: &handlers{app: app, cfg: cfg, storage: storage}}
}

// CreateFromURL is attachmentCreator with a URL: it stores the file at
// rawURL, downloaded with header, as a new attachment of the preset owned
// by actor. It returns nil when the file could not be fetched, is empty or,
// for an avatar, is not an image, as storeFromUrl does; that is logged.
func (c *Creator) CreateFromURL(actor *Actor, name, rawURL string, preset Preset, header http.Header) (*core.Record, error) {
	h := c.h
	if urls.IsInternal(h.cfg.URL, escapeStrayPercents(rawURL)) {
		return nil, nil
	}
	content, contentType, err := h.download(rawURL, h.cfg.MaxUploadSize(preset), header)
	if err != nil {
		h.app.Logger().Warn("Error fetching URL to upload", "url", loggedURL(rawURL), "error", err)
		return nil, nil
	}
	if len(content) == 0 {
		return nil, nil
	}
	if preset == PresetAvatar {
		if contentType, _ = DetectImageType(content); contentType == "" {
			h.app.Logger().Info("URL to upload is not a supported image", "url", loggedURL(rawURL))
			return nil, nil
		}
	}
	contentType = storedContentType(contentType)

	id := uuid.NewString()
	key := AttachmentKey(id, name, actor.ID)
	if err := h.storage.StoreReader(key, bytes.NewReader(content), contentType); err != nil {
		h.app.Logger().Error("Error uploading to file storage from URL", "url", loggedURL(rawURL), "error", err)
		return nil, nil
	}
	return h.saveAttachment(actor, newAttachment{ID: id, Key: key, Preset: preset, ContentType: contentType, Size: int64(len(content))})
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
