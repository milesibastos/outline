package documents

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file is documents.export.

const (
	// maxInlineImageSize and maxTotalInlineImageSize are HTMLHelper's limits
	// on images an HTML export inlines as data URIs.
	maxInlineImageSize      = 100 * 1024
	maxTotalInlineImageSize = 1024 * 1024

	// TextBundleHelper's names.
	textBundleText   = "text.markdown"
	textBundleInfo   = "info.json"
	textBundleAssets = "assets"

	// exportTimeout is how long an archive may take to send, past the
	// server's five-minute write timeout, as files.create allows uploads.
	exportTimeout = 30 * time.Minute

	// maxSignedURLSeconds is the longest signedUrls a time.Duration holds.
	maxSignedURLSeconds = float64(math.MaxInt64 / int64(time.Second))
)

// exportFormat is the file operation format the Accept header asks for, ""
// for none.
func exportFormat(accept string) string {
	switch {
	case strings.Contains(accept, "text/html"):
		return "html"
	case strings.Contains(accept, "text/markdown"):
		return "outline-markdown"
	case strings.Contains(accept, "application/x-textbundle"):
		return "textbundle"
	case strings.Contains(accept, "application/pdf"):
		return "pdf"
	}
	return ""
}

func (h *handlers) export(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	signedURLs, _, err := api.Get[float64](b, "signedUrls")
	if err != nil {
		return err
	}
	nested, err := b.Bool("includeChildDocuments", false)
	if err != nil {
		return err
	}
	d, err := loadExport(r, id)
	if err != nil {
		return err
	}
	format := exportFormat(r.E.Request.Header.Get("Accept"))
	if format == "pdf" {
		return api.IncorrectEditionError("PDF export is not available in the community edition")
	}
	if nested {
		if format == "" {
			return api.InvalidRequestError("format needed for exporting nested documents")
		}
		source := fileoperations.ExportSource{Name: displayTitle(d.Record), DocumentID: d.Id}

		// The owner is stored on the export, as a document can move out of
		// the personal collection after it was exported.
		if d.Collection != nil && d.Collection.GetString("ownerId") != "" {
			source.Options = map[string]any{"personalOwnerId": d.Collection.GetString("ownerId")}
		}
		return fileoperations.CreateExport(r, format, source)
	}

	data, err := content.DocumentData(r.Ctx, h.deps.Content, storedContent(d.Record), d.GetString("state"), d.GetString("text"))
	if err != nil {
		return err
	}

	// Markdown without a format only needs the attachments to sign them.
	var attachments []*core.Record
	if format != "" || signedURLs > 0 {
		if attachments, err = files.FindAttachments(r.E.App, d.GetString("teamId"), content.AttachmentIDs(data)); err != nil {
			return err
		}
	}

	var text, contentType, ext string
	if format == "html" {
		contentType, ext = "text/html", "html"
		text, err = documentHTML(r.Ctx, h.deps.Content, d.Record, data, true)
	} else {
		contentType, ext = "text/markdown", "md"
		text, err = h.exportMarkdown(r, d.Record, data, attachments, signedURLsExpiry(signedURLs))
	}
	if err != nil {
		return err
	}
	if format == "" {
		return api.OK(r.E, map[string]any{"data": text})
	}

	fileName := urls.Slugify(displayTitle(d.Record))
	modified := d.GetDateTime("updatedAt").Time()

	// An HTML export inlines small images that are referenced once as data
	// URIs. The other attachments go into a zip with the document.
	var external []*core.Record
	var replacements []string
	inlined := 0
	for _, a := range attachments {
		if format == "html" {
			if uri, size, ok := inlineImage(r.Ctx, h.deps.Storage, text, a, inlined); ok {
				replacements = append(replacements, files.RedirectURL(a.Id), uri)
				inlined += size
				continue
			}
		}
		external = append(external, a)
	}

	if format == "textbundle" {
		root := fileName + ".textbundle"
		used := map[string]bool{}
		return h.streamArchive(r, fileName+".textpack", external, replacements, func(a *core.Record) (string, string) {
			ref := textBundleAssetPath(files.AttachmentName(a), used)
			return path.Join(root, ref), urls.EncodeURI(ref)
		}, func(z *files.Archive, text string) error {
			if err := z.File(path.Join(root, textBundleInfo), textBundleInfoJSON(h.deps.Files.URL, d.Record), modified); err != nil {
				return err
			}
			return z.File(path.Join(root, textBundleText), []byte(text), modified)
		}, text)
	}

	// Without external attachments the document is self-contained and is
	// served as is.
	if len(external) == 0 {
		r.E.Response.Header().Set("Content-Disposition", files.ContentDisposition("attachment", fileName+"."+ext))
		return r.E.Blob(http.StatusOK, contentType, []byte(strings.NewReplacer(replacements...).Replace(text)))
	}
	return h.streamArchive(r, fileName+".zip", external, replacements, func(a *core.Record) (string, string) {
		location := path.Join("attachments", a.Id+files.Extension(a.GetString("contentType")))
		return location, location
	}, func(z *files.Archive, text string) error {
		return z.File(fileName+"."+ext, []byte(text), modified)
	}, text)
}

// exportMarkdown is documentMarkdown with the attachments' URLs signed for
// expiresIn when it is set.
func (h *handlers) exportMarkdown(r *service.Request, d *core.Record, data content.Data, attachments []*core.Record, expiresIn time.Duration) (string, error) {
	if expiresIn > 0 && len(attachments) > 0 {
		signed := make(map[string]string, len(attachments))
		for _, a := range attachments {
			url, err := h.deps.Files.SignedURL(a.GetString("key"), expiresIn)
			if err != nil {
				return "", err
			}
			signed[a.Id] = url
		}
		var err error
		if data, err = content.Apply(data, content.SignAttachmentURLs(signed)); err != nil {
			return "", err
		}
	}
	return documentMarkdown(r.Ctx, h.deps.Content, d, data)
}

// documentMarkdown is DocumentHelper.toMarkdown with commonMark: CommonMark
// with the title. An untitled document still gets its heading, as in Node.
func documentMarkdown(ctx context.Context, conv content.Converter, d *core.Record, data content.Data) (string, error) {
	title := content.MarkdownTitle(d.GetString("title"), d.GetString("icon"))
	return conv.ProsemirrorToMarkdown(ctx, data, content.MarkdownOptions{Title: &title, CommonMark: true})
}

// documentHTML is DocumentHelper.toHTML with centered: the document with
// its title and heading prefix.
func documentHTML(ctx context.Context, conv content.Converter, d *core.Record, data content.Data, includeMermaid bool) (string, error) {
	prefs := map[string]any{}
	_ = d.UnmarshalJSONField("preferences", &prefs)
	prefix, _ := prefs["headingPrefix"].(string)
	return conv.ProsemirrorToHTML(ctx, data, content.HTMLOptions{
		Title: d.GetString("title"), Centered: true, IncludeMermaid: includeMermaid, HeadingPrefix: prefix,
	})
}

// loadExport is documentLoader followed by authorize(user, "download"): a
// missing document is not found, a deleted one is only exported to who can
// restore it, and one imported during a trial needs a paid plan.
func loadExport(r *service.Request, id string) (*policy.Document, error) {
	rec, err := Find(r.E.App, id, true)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.GetBool("template") {
		return nil, api.NotFoundError()
	}
	docs, err := policy.LoadDocuments(r.E.App, r.Actor, []*core.Record{rec}, true)
	if err != nil {
		return nil, err
	}
	d := docs[0]
	action := "read"
	if d.IsDeleted() {
		action = "restore"
	}
	if !policy.CanDocument(r.Actor, action, d) {
		return nil, api.AuthorizationError()
	}
	if isTrialImport(rec) {
		return nil, api.PaymentRequiredError()
	}
	if !policy.CanDocument(r.Actor, "download", d) {
		return nil, api.AuthorizationError()
	}
	return d, nil
}

// signedURLsExpiry is how long signed attachment URLs last for the
// signedUrls seconds, zero for none. Any positive number signs, as in Node,
// and a number too large for a time.Duration lasts as long as one can.
func signedURLsExpiry(seconds float64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	return max(time.Second, time.Duration(min(seconds, maxSignedURLSeconds)*float64(time.Second)))
}

// storedContent is a document's content column, nil when it is null.
func storedContent(d *core.Record) content.Data {
	if records.IsNull(d, "content") {
		return nil
	}
	return content.Data(d.GetString("content"))
}

// displayTitle is Document.displayTitle.
func displayTitle(d *core.Record) string {
	if title := d.GetString("title"); title != "" {
		return title
	}
	return "Untitled"
}

// inlineImage is HTMLHelper.canInlineImage and inlineImage: the data URI
// of an image of at most 100KB, within the 1MB an export inlines in total
// after inlined bytes, that html references once, and its size. ok is
// false when the image is not inlined, including when its file cannot be
// read or is empty. The read stops at the limits, should the file be
// larger than its recorded size.
func inlineImage(ctx context.Context, storage *files.Storage, html string, a *core.Record, inlined int) (uri string, size int, ok bool) {
	size = a.GetInt("size")
	if inlineImageType(a) == "" || size == 0 || size > maxInlineImageSize || inlined+size > maxTotalInlineImageSize ||
		strings.Count(html, files.RedirectURL(a.Id)) != 1 {
		return "", 0, false
	}
	limit := int64(min(maxInlineImageSize, maxTotalInlineImageSize-inlined))
	buf, err := storage.ReadAtMost(ctx, a.GetString("key"), limit)
	if err != nil || len(buf) == 0 {
		return "", 0, false
	}
	return "data:" + inlineImageType(a) + ";base64," + base64.StdEncoding.EncodeToString(buf), len(buf), true
}

// inlineImageType is the media type of an image attachment, without its
// parameters, or "" for other attachments. The data URI of an inlined image
// uses it, so that a stored content type cannot add markup to the HTML.
func inlineImageType(a *core.Record) string {
	t, _, err := mime.ParseMediaType(a.GetString("contentType"))
	if err != nil || !strings.HasPrefix(t, "image/") {
		return ""
	}
	return t
}

// textBundleAssetPath is TextBundleHelper.assetPath: a name for an asset
// that is safe as a path component and unique within the bundle.
func textBundleAssetPath(name string, used map[string]bool) string {
	serialized := files.SerializeFilename(name)

	// path.parse: a leading dot starts the name, not an extension.
	ext := path.Ext(serialized)
	if ext == serialized {
		ext = ""
	}
	base := strings.TrimSuffix(serialized, ext)
	candidate := serialized
	if base == "" {
		candidate, base = "file", "file"
	}
	candidate = uniqueName(candidate, base, ext, func(s string) bool { return used[s] })
	used[candidate] = true
	return path.Join(textBundleAssets, candidate)
}

// uniqueName is name, or when it is taken, the first of "base (1)ext",
// "base (2)ext" and so on that is not.
func uniqueName(name, base, ext string, taken func(string) bool) string {
	for i := 1; taken(name); i++ {
		name = base + " (" + strconv.Itoa(i) + ")" + ext
	}
	return name
}

// textBundleInfoJSON is TextBundleHelper.info.
func textBundleInfoJSON(baseURL string, d *core.Record) []byte {
	// A struct keeps Outline's key order.
	info, _ := json.MarshalIndent(struct {
		Version           int    `json:"version"`
		Type              string `json:"type"`
		Transient         bool   `json:"transient"`
		CreatorIdentifier string `json:"creatorIdentifier"`
		CreatorURL        string `json:"creatorURL"`
		SourceURL         string `json:"sourceURL"`
	}{2, "net.daringfireball.markdown", false, "com.getoutline.outline", baseURL, baseURL + urls.DocumentPath(d.GetString("title"), d.GetString("urlId"))}, "", "  ")
	return info
}

// streamArchive responds with a zip archive named fileName. It adds each
// attachment at the entry place gives it, replaces the attachment's URL
// in text with the reference place gives, along with replacements, and
// lets finish add text. Once the response has started, an error can only
// cut it short.
func (h *handlers) streamArchive(r *service.Request, fileName string, attachments []*core.Record, replacements []string, place func(a *core.Record) (entry, ref string), finish func(z *files.Archive, text string) error, text string) error {
	// Large attachments can take longer to send than the server's write
	// timeout allows. Not every ResponseWriter supports deadlines
	// (httptest), so errors are ignored.
	_ = http.NewResponseController(r.E.Response).SetWriteDeadline(time.Now().Add(exportTimeout))

	hdr := r.E.Response.Header()
	hdr.Set("Content-Type", "application/zip")
	hdr.Set("Content-Disposition", files.ContentDisposition("attachment", fileName))
	r.E.Response.WriteHeader(http.StatusOK)
	z := files.NewArchive(r.Ctx, r.E.Response, h.deps.Storage, r.E.App.Logger())
	err := func() error {
		for _, a := range attachments {
			entry, ref := place(a)
			if err := z.Attachment(a, entry); err != nil {
				return err
			}
			replacements = append(replacements, files.RedirectURL(a.Id), ref)
		}
		if err := finish(z, strings.NewReplacer(replacements...).Replace(text)); err != nil {
			return err
		}
		return z.Close()
	}()
	if err != nil {
		r.E.App.Logger().Error("Failed to write the export", "error", err)

		// Abort the response so the client sees a broken archive rather
		// than a complete one.
		panic(http.ErrAbortHandler)
	}
	return nil
}
