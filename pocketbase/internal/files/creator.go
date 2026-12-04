package files

import (
	"bytes"
	"context"
	"net/http"
	"regexp"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/google/uuid"
)

// Creator creates attachments outside a request, as attachmentCreator does
// for the server's tasks.
type Creator struct{ h *handlers }

// NewCreator returns a Creator that stores files in storage.
func NewCreator(app core.App, cfg Config, storage *Storage) *Creator {
	cfg.WithDefaults()
	return &Creator{h: &handlers{app: app, cfg: cfg, storage: storage}}
}

// CreateFromURL is attachmentCreator with a URL: it stores the file at
// rawURL, downloaded with header, as a new attachment of the preset owned
// by actor. It returns nil when the file could not be fetched, is empty or,
// for an avatar, is not an image, as storeFromUrl does; that is logged.
// URLs of this server are not copied, and the download stops once ctx is
// done.
func (c *Creator) CreateFromURL(ctx context.Context, actor *Actor, name, rawURL string, preset Preset, header http.Header) (*core.Record, error) {
	h := c.h
	content, contentType, err := h.fetchFile(ctx, rawURL, h.cfg.MaxUploadSize(preset), header)
	if err != nil {
		h.app.Logger().Warn("Error fetching URL to upload", "url", loggedURL(rawURL), "error", err)
		return nil, nil
	}
	if preset == PresetAvatar {
		if contentType, _ = DetectImageType(content); contentType == "" {
			h.app.Logger().Info("URL to upload is not a supported image", "url", loggedURL(rawURL))
			return nil, nil
		}
	}

	id := uuid.NewString()
	key := AttachmentKey(id, name, actor.ID)
	if err := h.storage.StoreReader(key, bytes.NewReader(content), contentType); err != nil {
		h.app.Logger().Error("Error uploading to file storage from URL", "url", loggedURL(rawURL), "error", err)
		return nil, nil
	}
	rec, err := h.saveAttachment(actor, newAttachment{ID: id, Key: key, Preset: preset, ContentType: contentType, Size: int64(len(content))})
	if err != nil {
		// No record owns the stored file, so it would never be deleted.
		if delErr := h.storage.Delete(key); delErr != nil {
			h.app.Logger().Warn("Failed to delete a stored file after a failed attachment", "key", key, "error", delErr)
		}
		return nil, err
	}
	return rec, nil
}

// RedirectID is the attachment id of a RedirectURL, in the lowercase form
// ids are stored in, or "" when url is not one.
func RedirectID(url string) string {
	if m := redirectURL.FindStringSubmatch(url); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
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

// redirectURL matches a RedirectURL and captures its attachment id, which
// ends the URL or its id parameter.
var redirectURL = regexp.MustCompile(`attachments\.redirect\?id=([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:$|[&#])`)
