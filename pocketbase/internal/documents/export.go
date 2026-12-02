package documents

import (
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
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
	d, err := load(r, r.E.App, id, "download", false)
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
		source := collections.ExportSource{Name: displayTitle(d.Record), DocumentID: d.Id}

		// The owner is stored on the export, as a document can move out of
		// the personal collection after it was exported.
		if d.Collection != nil && d.Collection.GetString("ownerId") != "" {
			source.Options = map[string]any{"personalOwnerId": d.Collection.GetString("ownerId")}
		}
		return collections.CreateExport(r, format, source)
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
		prefs := map[string]any{}
		_ = d.UnmarshalJSONField("preferences", &prefs)
		prefix, _ := prefs["headingPrefix"].(string)
		text, err = h.deps.Content.ProsemirrorToHTML(r.Ctx, data, content.HTMLOptions{
			Title: d.GetString("title"), Centered: true, IncludeMermaid: true, HeadingPrefix: prefix,
		})
	} else {
		contentType, ext = "text/markdown", "md"
		text, err = h.exportMarkdown(r, d.Record, data, attachments, time.Duration(signedURLs)*time.Second)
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
		if format == "html" && canInlineImage(text, a, inlined) {
			if buf, err := h.deps.Storage.Read(a.GetString("key")); err == nil && len(buf) <= maxInlineImageSize && inlined+len(buf) <= maxTotalInlineImageSize {
				replacements = append(replacements, files.RedirectURL(a.Id), "data:"+a.GetString("contentType")+";base64,"+base64.StdEncoding.EncodeToString(buf))
				inlined += len(buf)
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
			return path.Join(root, ref), (&url.URL{Path: ref}).EscapedPath()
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
		r.E.Response.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName + "." + ext}))
		return r.E.Blob(http.StatusOK, contentType, []byte(strings.NewReplacer(replacements...).Replace(text)))
	}
	return h.streamArchive(r, fileName+".zip", external, replacements, func(a *core.Record) (string, string) {
		location := path.Join("attachments", a.Id+files.Extension(a.GetString("contentType")))
		return location, location
	}, func(z *files.Archive, text string) error {
		return z.File(fileName+"."+ext, []byte(text), modified)
	}, text)
}

// exportMarkdown is DocumentHelper.toMarkdown for an export: CommonMark
// with the title, and the attachments' URLs signed for expiresIn when it
// is set.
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
	title := content.MarkdownTitle(d.GetString("title"), d.GetString("icon"))
	return h.deps.Content.ProsemirrorToMarkdown(r.Ctx, data, content.MarkdownOptions{Title: title, CommonMark: true})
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

// canInlineImage is HTMLHelper.canInlineImage: an image of at most 100KB,
// within the 1MB the export inlines in total, that html references once.
func canInlineImage(html string, a *core.Record, inlined int) bool {
	size := a.GetInt("size")
	if !strings.HasPrefix(a.GetString("contentType"), "image/") || size == 0 || size > maxInlineImageSize || inlined+size > maxTotalInlineImageSize {
		return false
	}
	return strings.Count(html, files.RedirectURL(a.Id)) == 1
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
	for i := 1; used[candidate]; i++ {
		candidate = base + " (" + strconv.Itoa(i) + ")" + ext
	}
	used[candidate] = true
	return path.Join(textBundleAssets, candidate)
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
	hdr := r.E.Response.Header()
	hdr.Set("Content-Type", "application/zip")
	hdr.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName}))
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
