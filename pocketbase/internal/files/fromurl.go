package files

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// errUploadFromURL is the error of UploadAttachmentFromUrlTask when the file
// could not be fetched or stored.
const errUploadFromURL = "Failed to upload file from URL"

// NewFetchClient returns the client attachments.createFromUrl downloads
// with, the options of storeFromUrl in the Node server: private addresses
// are blocked unless listed in ALLOWED_PRIVATE_IP_ADDRESSES, at most 3
// redirects, and 10 seconds for the whole download.
func NewFetchClient() *http.Client {
	return fetch.NewClient(fetch.Options{Timeout: 10 * time.Second, MaxRedirects: 3})
}

// --- attachments.createFromUrl ---------------------------------------------

// createFromURL ports attachments.createFromUrl: it creates a document
// attachment and fills it with the file at a remote or data: URL. The Node
// server runs UploadAttachmentFromUrlTask and waits for it; this downloads in
// the request instead, with the same outcome: the attachment, or a 400 and
// no attachment.
func (h *handlers) createFromURL(e *core.RequestEvent) error {
	actor, err := h.requireActor(e)
	if err != nil {
		return err
	}
	var body struct {
		ID         string  `json:"id" form:"id"`
		URL        *string `json:"url" form:"url"`
		DocumentID string  `json:"documentId" form:"documentId"`
		Preset     Preset  `json:"preset" form:"preset"`
	}
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("invalid request body")
	}
	if body.URL == nil {
		return api.ValidationError("url: Required")
	}
	var ok bool
	if body.ID != "" {
		if body.ID, ok = urls.CanonicalUUID(body.ID); !ok {
			return api.ValidationError("id: must be a valid uuid")
		}
	}
	if body.DocumentID != "" {
		if body.DocumentID, ok = urls.CanonicalUUID(body.DocumentID); !ok {
			return api.ValidationError("documentId: must be a valid uuid")
		}
	}
	if body.Preset == "" {
		body.Preset = PresetDocumentAttachment
	}
	if body.Preset != PresetDocumentAttachment || body.DocumentID == "" {
		return api.ValidationError("Only document attachments can be created from a URL")
	}
	if err := h.authorizeDocument(h.cfg.CanUpdateDocument, actor, body.DocumentID); err != nil {
		return err
	}

	id := body.ID
	if id == "" {
		id = uuid.NewString()
	}
	name, ok := fileNameFromURL(*body.URL)
	if !ok {
		name = "file"
	}
	collection, err := h.app.FindCachedCollectionByNameOrId(attachmentsCollection)
	if err != nil {
		return err
	}
	rec := core.NewRecord(collection)
	rec.Id = id
	rec.Set("key", AttachmentKey(id, name, actor.ID))
	rec.Set("acl", h.cfg.ACL(body.Preset))
	rec.Set("size", 0)
	rec.Set("contentType", "application/octet-stream")
	rec.Set("documentId", body.DocumentID)
	rec.Set("teamId", actor.TeamID)
	rec.Set("userId", actor.ID)
	if exp := Expiry(body.Preset, time.Now()); !exp.IsZero() {
		rec.Set("expiresAt", exp)
	}
	if err := h.app.Save(rec); err != nil {
		if _, findErr := h.app.FindRecordById(attachmentsCollection, id); findErr == nil {
			return api.ValidationError("An attachment with this id already exists")
		}
		return err
	}

	if err := h.uploadFromURL(rec, *body.URL, h.cfg.MaxUploadSize(body.Preset)); err != nil {
		// The stored file, if any, goes with the record.
		if delErr := h.app.Delete(rec); delErr != nil {
			e.App.Logger().Warn("Failed to delete attachment after a failed upload", "id", rec.Id, "error", delErr)
		}
		return api.InvalidRequestError(err.Error())
	}
	return api.OK(e, map[string]any{"data": present(rec)})
}

// uploadFromURL ports UploadAttachmentFromUrlTask and storeFromUrl: it
// stores the file at rawURL under the attachment's key and records its size
// and content type. Download failures are logged and reported as
// errUploadFromURL, as in the Node server.
func (h *handlers) uploadFromURL(rec *core.Record, rawURL string, maxSize int64) error {
	key := rec.GetString("key")
	if h.isInternalURL(rawURL) {
		return errors.New(errUploadFromURL)
	}
	content, contentType, err := h.download(rawURL, maxSize)
	if err != nil {
		h.app.Logger().Warn("Error fetching URL to upload", "url", rawURL, "key", key, "error", err)
		return errors.New(errUploadFromURL)
	}
	if len(content) == 0 {
		return errors.New(errUploadFromURL)
	}
	if err := h.storage.StoreReader(key, bytes.NewReader(content), contentType); err != nil {
		h.app.Logger().Error("Error uploading to file storage from URL", "url", rawURL, "key", key, "error", err)
		return errors.New(errUploadFromURL)
	}
	rec.Set("size", len(content))
	rec.Set("contentType", contentType)
	return h.app.Save(rec)
}

// base64URL matches data: URLs, like isBase64Url in shared/utils/urls.ts.
var base64URL = regexp.MustCompile(`(?i)^data:([a-z]+/[^;]+);base64,(.*)`)

// download returns the content and content type at rawURL, a data: URL or
// a remote URL fetched with the browser user agent, failing above maxSize.
func (h *handlers) download(rawURL string, maxSize int64) ([]byte, string, error) {
	if m := base64URL.FindStringSubmatch(rawURL); m != nil {
		content, err := base64.StdEncoding.DecodeString(m[2])
		if err != nil {
			return nil, "", err
		}
		if int64(len(content)) > maxSize {
			return nil, "", fmt.Errorf("base64 URL exceeds size limit of %d bytes", maxSize)
		}
		return content, m[1], nil
	}

	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", fetch.UserAgent)
	res, err := h.cfg.FetchClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, "", fmt.Errorf("error fetching URL to upload: %d", res.StatusCode)
	}
	content, err := io.ReadAll(io.LimitReader(res.Body, maxSize+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(content)) > maxSize {
		return nil, "", fmt.Errorf("content size over limit: %d", maxSize)
	}
	contentType := res.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return content, contentType, nil
}

// isInternalURL reports whether rawURL points at this server, like
// isInternalUrl in shared/utils/urls.ts: storeFromUrl does not copy those.
func (h *handlers) isInternalURL(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	if strings.HasPrefix(rawURL, "/") {
		return true
	}
	if h.cfg.URL == "" {
		return false
	}
	self, err := url.Parse(h.cfg.URL)
	if err != nil {
		return false
	}
	target, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(self.Hostname(), target.Hostname()) && self.Port() == target.Port()
}

// fileNameFromURL is getFileNameFromUrl from shared/utils/files.ts: the
// last segment of the URL's path, percent-decoded when possible. It reports
// false for strings that are not absolute URLs. The URL is split by hand
// because, unlike WHATWG URL parsing, url.Parse rejects malformed
// percent-encoding, which the Node server keeps as is.
func fileNameFromURL(rawURL string) (string, bool) {
	scheme, rest, ok := strings.Cut(rawURL, ":")
	if !ok || !validScheme(scheme) {
		return "", false
	}
	rest, _, _ = strings.Cut(rest, "#")
	rest, _, _ = strings.Cut(rest, "?")
	if after, ok := strings.CutPrefix(rest, "//"); ok {
		// Drop the authority.
		_, path, found := strings.Cut(after, "/")
		if !found {
			return "", true
		}
		rest = path
	}
	name := rest[strings.LastIndex(rest, "/")+1:]
	if decoded, err := url.PathUnescape(name); err == nil {
		return decoded, true
	}
	return name, true
}

// validScheme reports whether s is a URL scheme: a letter followed by
// letters, digits, "+", "-" or ".".
func validScheme(s string) bool {
	for i, c := range s {
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (i == 0 || !(c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.')) {
			return false
		}
	}
	return s != ""
}
