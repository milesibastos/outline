package files

import (
	"bytes"
	"cmp"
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
	if err := cmp.Or(canonicalUUID("id", &body.ID), canonicalUUID("documentId", &body.DocumentID)); err != nil {
		return err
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

	id := cmp.Or(body.ID, uuid.NewString())
	name, ok := fileNameFromURL(*body.URL)
	if !ok {
		name = "file"
	}
	// Saved before the download, as in the Node server, so a taken id fails
	// without fetching anything.
	rec, err := h.saveAttachment(actor, newAttachment{
		ID: id, Key: AttachmentKey(id, name, actor.ID), Preset: body.Preset,
		ContentType: "application/octet-stream", DocumentID: body.DocumentID,
	})
	if err != nil {
		return err
	}
	if err := h.uploadFromURL(rec, *body.URL, h.cfg.MaxUploadSize(body.Preset)); err != nil {
		e.App.Logger().Warn("Failed to upload attachment from URL", "url", *body.URL, "id", rec.Id, "error", err)
		// The stored file, if any, goes with the record.
		if delErr := h.app.Delete(rec); delErr != nil {
			e.App.Logger().Warn("Failed to delete attachment after a failed upload", "id", rec.Id, "error", delErr)
		}
		return api.InvalidRequestError("Failed to upload file from URL")
	}
	return api.OK(e, map[string]any{"data": Present(rec)})
}

// uploadFromURL ports UploadAttachmentFromUrlTask and storeFromUrl: it
// stores the file at rawURL under the attachment's key and records its size
// and content type. URLs of this server are not copied.
func (h *handlers) uploadFromURL(rec *core.Record, rawURL string, maxSize int64) error {
	if urls.IsInternal(h.cfg.URL, rawURL) {
		return errors.New("the URL points at this server")
	}
	body, contentType, err := h.open(rawURL, maxSize)
	if err != nil {
		return err
	}
	defer body.Close()
	content := &limitedReader{r: body, remaining: maxSize}
	if err := h.storage.StoreReader(rec.GetString("key"), content, contentType); err != nil {
		return err
	}
	if content.read == 0 {
		return errors.New("the file is empty")
	}
	rec.Set("size", content.read)
	rec.Set("contentType", contentType)
	return h.app.Save(rec)
}

// open returns the content and content type at rawURL: a data: URL, or a
// remote URL fetched with the browser user agent.
func (h *handlers) open(rawURL string, maxSize int64) (io.ReadCloser, string, error) {
	if contentType, data, ok := parseBase64URL(rawURL); ok {
		if int64(base64.StdEncoding.DecodedLen(len(data))) > maxSize+2 {
			return nil, "", errTooLarge(maxSize)
		}
		content, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return nil, "", err
		}
		return io.NopCloser(bytes.NewReader(content)), contentType, nil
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
	if res.StatusCode < 200 || res.StatusCode > 299 {
		res.Body.Close()
		return nil, "", fmt.Errorf("error fetching URL to upload: %d", res.StatusCode)
	}
	return res.Body, cmp.Or(res.Header.Get("Content-Type"), "application/octet-stream"), nil
}

// parseBase64URL splits a data: URL with base64 content into its media
// type and data, like isBase64Url in shared/utils/urls.ts.
func parseBase64URL(rawURL string) (contentType, data string, ok bool) {
	if len(rawURL) < 5 || !strings.EqualFold(rawURL[:5], "data:") {
		return "", "", false
	}
	contentType, data, ok = strings.Cut(rawURL[5:], ";base64,")
	if !ok || !mediaType.MatchString(contentType) {
		return "", "", false
	}
	return contentType, data, true
}

// mediaType is the media type part of isBase64Url's pattern.
var mediaType = regexp.MustCompile(`(?i)^[a-z]+/[^;]+$`)

func errTooLarge(maxSize int64) error {
	return fmt.Errorf("the file is over the size limit of %d bytes", maxSize)
}

// limitedReader reads r, counting the bytes, and fails once more than
// remaining bytes come, so the store aborts the write.
type limitedReader struct {
	r         io.Reader
	remaining int64
	read      int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.read += int64(n)
	if l.read > l.remaining {
		return n, errTooLarge(l.remaining)
	}
	return n, err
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
