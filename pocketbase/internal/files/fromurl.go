package files

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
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

const (
	// defaultContentType is the content type of files whose type is unknown.
	defaultContentType = "application/octet-stream"
	// maxContentTypeLength is the longest content type an attachment record
	// keeps.
	maxContentTypeLength = 255
	// maxLoggedURLLength caps the URLs written to the logs.
	maxLoggedURLLength = 2048
)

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
	rec, err := h.saveFromURL(e.Request.Context(), 0, actor, id, name, body.DocumentID, *body.URL, body.Preset)
	if rec == nil {
		return err
	}
	if err != nil {
		e.App.Logger().Warn("Failed to upload attachment from URL", "url", loggedURL(*body.URL), "id", rec.Id, "error", err)
		return api.InvalidRequestError("Failed to upload file from URL")
	}
	return api.OK(e, map[string]any{"data": Present(rec)})
}

// CopyToAttachments is the copy of ProsemirrorHelper.replaceImagesWithAttachments:
// it stores the files that sources point at as document attachments of
// actor, in no document, and returns the redirect URL of each copied
// source URL. URLs that are not absolute, point at this server, or fail to
// download are left out. Downloads run ten at a time and share
// cfg.RequestTimeout, at most 10 seconds each.
func CopyToAttachments(ctx context.Context, app core.App, cfg *Config, storage *Storage, actor *Actor, sources []content.ImageSource) map[string]string {
	redirects, _ := copyToAttachments(ctx, app, cfg, storage, actor, sources)
	return redirects
}

// copyToAttachments is CopyToAttachments, which also returns the ids of the
// attachments it saved.
func copyToAttachments(ctx context.Context, app core.App, cfg *Config, storage *Storage, actor *Actor, sources []content.ImageSource) (map[string]string, []string) {
	if len(sources) == 0 {
		return nil, nil
	}

	// A copy with the defaults, so a configuration that missed them neither
	// downloads without a client nor times out at once.
	h := &handlers{app: app, cfg: *cfg, storage: storage}
	h.cfg.WithDefaults()

	// Outline divides the time by every source, copied or not.
	timeout := min(h.cfg.RequestTimeout/time.Duration(len(sources)), 10*time.Second)

	// Each URL is copied once.
	var pending []content.ImageSource
	seen := map[string]bool{}
	for _, s := range sources {
		if seen[s.URL] || !isAbsoluteURL(s.URL) || urls.IsInternal(h.cfg.URL, escapeStrayPercents(s.URL)) {
			continue
		}
		seen[s.URL] = true
		pending = append(pending, s)
	}

	ids := make([]string, len(pending))
	slots := make(chan struct{}, maxConcurrentCopies)
	var wg sync.WaitGroup
	for i, s := range pending {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			rec, err := h.saveFromURL(ctx, timeout, actor, uuid.NewString(), s.Name, "", s.URL, PresetDocumentAttachment)
			if err != nil {
				app.Logger().Warn("Failed to download image for attachment", "src", loggedURL(s.URL), "error", err)
				return
			}
			ids[i] = rec.Id
		})
	}
	wg.Wait()

	redirects := map[string]string{}
	var saved []string
	for i, s := range pending {
		if ids[i] != "" {
			redirects[s.URL] = RedirectURL(ids[i])
			saved = append(saved, ids[i])
		}
	}
	return redirects, saved
}

// ReplaceImagesWithAttachments is ProsemirrorHelper.replaceImagesWithAttachments:
// the document with the files that its images, videos and data: links
// point at copied to attachments of actor (CopyToAttachments), and pointing
// at the copies. It also returns the ids of the copies, for the caller to
// delete with DeleteAttachments when the work they were made for fails.
// On error no copy is left.
func ReplaceImagesWithAttachments(ctx context.Context, app core.App, cfg *Config, storage *Storage, actor *Actor, doc content.Data) (content.Data, []string, error) {
	copies := CopyToAttachments(ctx, app, cfg, storage, actor, content.ImageSources(doc))
	if len(copies) == 0 {
		return doc, nil, nil
	}
	ids := make([]string, 0, len(copies))
	for _, u := range copies {
		ids = append(ids, RedirectID(u))
	}
	out, err := content.Apply(doc, content.ReplaceImageSources(copies))
	if err != nil {
		DeleteAttachments(app, actor.TeamID, ids)
		return nil, nil, err
	}
	return out, ids, nil
}

// DeleteAttachments deletes the attachments ids of the team teamID, with
// their files (DeleteAttachment). It cleans up the copies of an import that
// failed after copying its images, which Outline leaves behind. Failures
// are logged.
func DeleteAttachments(app core.App, teamID string, ids []string) {
	for _, id := range ids {
		if err := DeleteAttachment(app, DeleteAttachmentProps{TeamID: teamID, AttachmentID: id}); err != nil {
			app.Logger().Warn("Failed to delete an unused attachment", "id", id, "error", err)
		}
	}
}

// ReplaceMarkdownImages is TextHelper.replaceImagesWithAttachments: the
// Markdown with the files of its images copied to attachments of actor
// (CopyToAttachments) and every occurrence of each copied URL pointing at
// its copy, and the ids of the copies. With base64Only, only data: URLs are
// copied, as documentUpdater asks. conv parses the Markdown, as parseImages
// does; Markdown without "![" has no image (and with base64Only, without
// "data:" none to copy), so it is not sent to be parsed.
//
// Node saves the copies in the request's transaction, which rolls them
// back when the request fails afterwards; a caller that fails before it
// saves the Markdown deletes them with DeleteAttachments instead.
func ReplaceMarkdownImages(ctx context.Context, app core.App, cfg *Config, storage *Storage, conv content.Converter, actor *Actor, markdown string, base64Only bool) (string, []string, error) {
	if !strings.Contains(markdown, "![") || (base64Only && !strings.Contains(markdown, "data:")) {
		return markdown, nil, nil
	}
	doc, err := conv.MarkdownToProsemirror(ctx, markdown)
	if err != nil {
		return "", nil, err
	}
	images := content.Images(doc)
	if base64Only {
		// Case-sensitive, as documentUpdater's startsWith("data:").
		images = slices.DeleteFunc(images, func(s content.ImageSource) bool { return !strings.HasPrefix(s.URL, "data:") })
	}
	copies, ids := copyToAttachments(ctx, app, cfg, storage, actor, images)
	if len(copies) == 0 {
		return markdown, nil, nil
	}

	// Where several URLs match at one place, the Replacer takes the one
	// passed first, so the longer URLs come first: a URL that starts
	// another does not cut it short.
	froms := slices.SortedFunc(maps.Keys(copies), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b))
	})
	pairs := make([]string, 0, 2*len(froms))
	for _, from := range froms {
		pairs = append(pairs, from, copies[from])
	}
	return strings.NewReplacer(pairs...).Replace(markdown), ids, nil
}

// DeleteAttachments deletes the attachments of the team teamID with ids,
// and their files, such as the copies of ReplaceMarkdownImages for a
// request that failed. Failures are logged.
func DeleteAttachments(app core.App, teamID string, ids []string) {
	for _, id := range ids {
		if err := DeleteAttachment(app, DeleteAttachmentProps{TeamID: teamID, AttachmentID: id}); err != nil {
			app.Logger().Warn("Failed to delete a copied image", "id", id, "error", err)
		}
	}
}

// maxConcurrentCopies is how many files CopyToAttachments downloads at once.
const maxConcurrentCopies = 10

// isAbsoluteURL approximates URL.canParse without a base: a scheme and,
// for hierarchical URLs, a host. Like WHATWG URL parsing, it ignores tabs
// and newlines, such as those of a data: URL wrapped over lines, and
// accepts stray "%" signs, which url.Parse rejects.
func isAbsoluteURL(s string) bool {
	s = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, s)
	u, err := url.Parse(escapeStrayPercents(s))
	return err == nil && u.Scheme != "" && (u.Opaque != "" || u.Host != "")
}

// Downloadable is isDownloadableUrl: link is base64 data, or an absolute
// URL with a host that is not the server at baseURL, so an import can
// download it, unlike a path within its archive.
func Downloadable(baseURL, link string) bool {
	if link == "" || urls.IsInternal(baseURL, escapeStrayPercents(link)) {
		return false
	}
	if _, _, ok := parseBase64URL(link); ok {
		return true
	}
	u, err := url.Parse(escapeStrayPercents(link))
	return err == nil && u.Scheme != "" && u.Host != ""
}

// saveFromURL saves a new attachment named name and fills it with the file
// at rawURL. A timeout over zero limits the download, once the attachment
// is saved, as Node's fetch timeout does. The record is nil when the save
// fails, such as for a taken id; a failed download returns the deleted
// record with fill's error.
func (h *handlers) saveFromURL(ctx context.Context, timeout time.Duration, actor *Actor, id, name, documentID, rawURL string, preset Preset) (*core.Record, error) {
	rec, err := h.saveAttachment(actor, newAttachment{
		ID: id, Key: AttachmentKey(id, name, actor.ID), Preset: preset,
		ContentType: defaultContentType, DocumentID: documentID,
	})
	if err != nil {
		return nil, err
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return rec, h.fill(ctx, rec, rawURL, preset)
}

// fill uploads the file at rawURL to the new attachment rec. When that
// fails it deletes rec, and with it the stored file, if any.
func (h *handlers) fill(ctx context.Context, rec *core.Record, rawURL string, preset Preset) error {
	err := h.uploadFromURL(ctx, rec, rawURL, h.cfg.MaxUploadSize(preset))
	if err == nil {
		return nil
	}
	if delErr := h.app.Delete(rec); delErr != nil {
		h.app.Logger().Warn("Failed to delete attachment after a failed upload", "id", rec.Id, "error", delErr)
	}
	return err
}

// uploadFromURL ports UploadAttachmentFromUrlTask and storeFromUrl: it
// stores the file at rawURL under the attachment's key and records its size
// and content type. URLs of this server are not copied.
func (h *handlers) uploadFromURL(ctx context.Context, rec *core.Record, rawURL string, maxSize int64) error {
	content, contentType, err := h.fetchFile(ctx, rawURL, maxSize, nil)
	if err != nil {
		return err
	}
	if err := h.storage.StoreReader(rec.GetString("key"), bytes.NewReader(content), contentType); err != nil {
		return err
	}
	rec.Set("size", len(content))
	rec.Set("contentType", contentType)

	// The attachment is read again, as a save writes every field: a change
	// made while the file downloaded, such as an import moving it to its
	// document, is kept.
	return h.app.RunInTransaction(func(tx core.App) error {
		stored, err := tx.FindRecordById(attachmentsCollection, rec.Id)
		if err != nil {
			return err
		}
		stored.Set("size", len(content))
		stored.Set("contentType", contentType)
		return tx.Save(stored)
	})
}

// fetchFile is the part of storeFromUrl both uploads share: the content of
// rawURL, downloaded in full before it is stored so the download timeout
// covers only the download, not a slow write to S3, and its content type
// as stored. URLs of this server and empty files fail, and so does the
// download once ctx is done.
func (h *handlers) fetchFile(ctx context.Context, rawURL string, maxSize int64, header http.Header) ([]byte, string, error) {
	// Check the URL as it is fetched, with stray "%" signs encoded.
	if urls.IsInternal(h.cfg.URL, escapeStrayPercents(rawURL)) {
		return nil, "", errors.New("the URL points at this server")
	}
	content, contentType, err := h.download(ctx, rawURL, maxSize, header)
	if err != nil {
		return nil, "", err
	}
	if len(content) == 0 {
		return nil, "", errors.New("the file is empty")
	}
	return content, storedContentType(contentType), nil
}

// download returns the content and content type at rawURL: a data: URL, or a
// remote URL fetched with header and, unless it sets one, the browser user
// agent. It fails once the content is over maxSize bytes, without reading
// the rest.
func (h *handlers) download(ctx context.Context, rawURL string, maxSize int64, header http.Header) ([]byte, string, error) {
	if contentType, data, ok := parseBase64URL(rawURL); ok {
		content, err := decodeBase64(data, maxSize)
		if err != nil {
			return nil, "", err
		}
		return content, contentType, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, escapeStrayPercents(rawURL), nil)
	if err != nil {
		return nil, "", err
	}

	// Canonical keys, so the client strips credentials on redirects to
	// other hosts and the user agent below is found.
	for k, v := range header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", fetch.UserAgent)
	}
	res, err := h.cfg.FetchClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, "", fmt.Errorf("error fetching URL to upload: %d", res.StatusCode)
	}

	// A declared length over the limit fails without downloading anything.
	if res.ContentLength > maxSize {
		return nil, "", errTooLarge(maxSize)
	}
	content, err := readAtMost(res.Body, maxSize)
	if err != nil {
		return nil, "", err
	}
	return content, cmp.Or(res.Header.Get("Content-Type"), defaultContentType), nil
}

// readAtMost reads r to the end, failing as soon as more than maxSize bytes
// come instead of reading the rest.
func readAtMost(r io.Reader, maxSize int64) ([]byte, error) {
	// One byte past the limit tells a file over it from one that fills it.
	// There is no byte past math.MaxInt64, and adding one would overflow.
	limit := maxSize
	if limit < math.MaxInt64 {
		limit++
	}
	content, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > maxSize {
		return nil, errTooLarge(maxSize)
	}
	return content, nil
}

// storedContentType returns the content type a downloaded file is stored
// with: the declared one, normalized so the storage accepts it, without its
// parameters when they are malformed or too long for the record, and
// defaultContentType when the media type itself cannot be parsed.
func storedContentType(declared string) string {
	typ, params, err := mime.ParseMediaType(declared)
	if err != nil && !errors.Is(err, mime.ErrInvalidMediaParameter) {
		return defaultContentType
	}
	contentType := mime.FormatMediaType(typ, params)
	if contentType == "" || len(contentType) > maxContentTypeLength {
		contentType = mime.FormatMediaType(typ, nil)
	}
	if contentType == "" || len(contentType) > maxContentTypeLength {
		return defaultContentType
	}
	return contentType
}

// hasDataScheme reports whether rawURL is a data: URL.
func hasDataScheme(rawURL string) bool {
	return len(rawURL) >= 5 && strings.EqualFold(rawURL[:5], "data:")
}

// parseBase64URL splits a data: URL with base64 content into its media
// type and data, like isBase64Url in shared/utils/urls.ts: the media type
// runs to the first ";", which has to start ";base64," in any case.
func parseBase64URL(rawURL string) (contentType, data string, ok bool) {
	const marker = "base64,"
	if !hasDataScheme(rawURL) {
		return "", "", false
	}
	contentType, data, ok = strings.Cut(rawURL[5:], ";")
	if !ok || len(data) < len(marker) || !strings.EqualFold(data[:len(marker)], marker) ||
		!mediaType.MatchString(contentType) {
		return "", "", false
	}
	return contentType, data[len(marker):], true
}

// mediaType is the media type part of isBase64Url's pattern.
var mediaType = regexp.MustCompile(`(?i)^[a-z]+/[^;]+$`)

// decodeBase64 decodes data like Buffer.from(data, "base64") in the Node
// server: whitespace is ignored, padding is optional and the URL-safe
// alphabet is accepted. It fails without decoding when the result would be
// over maxSize bytes.
func decodeBase64(data string, maxSize int64) ([]byte, error) {
	data = strings.TrimRight(strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\v', '\f', '\r':
			return -1
		case '-':
			return '+'
		case '_':
			return '/'
		}
		return r
	}, data), "=")
	if int64(base64.RawStdEncoding.DecodedLen(len(data))) > maxSize {
		return nil, errTooLarge(maxSize)
	}
	return base64.RawStdEncoding.DecodeString(data)
}

// escapeStrayPercents encodes the "%" signs of rawURL that do not start a
// percent-encoded byte. WHATWG URL parsing, and so the Node server, keeps
// them, but url.Parse rejects the URL.
func escapeStrayPercents(rawURL string) string {
	if !strings.Contains(rawURL, "%") {
		return rawURL
	}
	var b strings.Builder
	for i := 0; i < len(rawURL); i++ {
		if rawURL[i] == '%' && (i+2 >= len(rawURL) || !isHex(rawURL[i+1]) || !isHex(rawURL[i+2])) {
			b.WriteString("%25")
			continue
		}
		b.WriteByte(rawURL[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// loggedURL shortens rawURL for the logs: a data: URL carries the whole
// file, so only its media type and length are kept, and other URLs are cut
// at maxLoggedURLLength bytes.
func loggedURL(rawURL string) string {
	if hasDataScheme(rawURL) {
		header, _, _ := strings.Cut(rawURL, ",")
		return fmt.Sprintf("%s,… (%d bytes)", truncateUTF8(header, 100), len(rawURL))
	}
	if len(rawURL) > maxLoggedURLLength {
		return truncateUTF8(rawURL, maxLoggedURLLength) + "…"
	}
	return rawURL
}

func errTooLarge(maxSize int64) error {
	return fmt.Errorf("the file is over the size limit of %d bytes", maxSize)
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
