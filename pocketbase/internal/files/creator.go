package files

import (
	"bytes"
	"context"
	"net/http"
	"regexp"

	"github.com/google/uuid"
	"github.com/pocketbase/pocketbase/core"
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
// downloads and stores the file as storeFromUrl does (fetchAndStore), then
// saves an attachment owned by actor for it. As in Outline, a file that
// could not be copied is only logged and returns a nil attachment with no
// error. Unlike attachments.createFromUrl, the record is saved only once the
// file is stored.
func CreateFromURL(ctx context.Context, app core.App, cfg *Config, storage *Storage, actor *Actor, in FromURL) (*core.Record, error) {
	// A copy with the defaults, as in CopyToAttachments.
	h := &handlers{app: app, cfg: *cfg, storage: storage}
	h.cfg.WithDefaults()

	id := uuid.NewString()
	key := AttachmentKey(id, in.Name, actor.ID)
	content, contentType, err := h.fetchAndStore(ctx, key, in.URL, in.Preset, in.Header)
	if err != nil {
		app.Logger().Warn("Error uploading from URL", "url", loggedURL(in.URL), "error", err)
		return nil, nil
	}
	return h.saveAttachment(actor, newAttachment{
		ID: id, Key: key, Preset: in.Preset, ContentType: contentType, Size: int64(len(content)),
	})
}

// RedirectID is the attachment id of a RedirectURL, or "" when url is not
// one.
func RedirectID(url string) string {
	if m := redirectURL.FindStringSubmatch(url); m != nil {
		return m[1]
	}
	return ""
}

var redirectURL = regexp.MustCompile(`attachments\.redirect\?id=([0-9a-fA-F-]{36})`)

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
