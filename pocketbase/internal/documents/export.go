package documents

import (
	"archive/zip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/filesystem"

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
		return &api.Error{Status: http.StatusPaymentRequired, ID: "incorrect_edition", Message: "PDF export is not available in the community edition"}
	}
	if nested {
		if format == "" {
			return api.InvalidRequestError("format needed for exporting nested documents")
		}
		// The owner is stored on the export, as a document can move out of
		// the personal collection after it was exported.
		var options any
		if d.Collection != nil && d.Collection.GetString("ownerId") != "" {
			options = map[string]any{"personalOwnerId": d.Collection.GetString("ownerId")}
		}
		return collections.CreateExport(r, displayTitle(d.Record), format, map[string]any{"documentId": d.Id, "options": options})
	}

	stored := content.Data(nil)
	if !records.IsNull(d.Record, "content") {
		stored = content.Data(d.GetString("content"))
	}
	data, err := content.DocumentData(r.Ctx, h.deps.Content, stored, d.GetString("state"), d.GetString("text"))
	if err != nil {
		return err
	}
	attachments, err := documentAttachments(r.E.App, d.GetString("teamId"), data)
	if err != nil {
		return err
	}
	toMarkdown := func() (string, error) {
		md := data
		if signedURLs > 0 && len(attachments) > 0 {
			signed := map[string]string{}
			for _, a := range attachments {
				if signed[a.Id], err = h.deps.Files.SignedURL(a.GetString("key"), time.Duration(signedURLs)*time.Second); err != nil {
					return "", err
				}
			}
			if md, err = content.Apply(data, content.SignAttachmentURLs(signed)); err != nil {
				return "", err
			}
		}
		title := d.GetString("title")
		if icon := d.GetString("icon"); content.IsEmojiIcon(icon) {
			title = icon + " " + title
		}
		return h.deps.Content.ProsemirrorToMarkdown(r.Ctx, md, content.MarkdownOptions{Title: title, CommonMark: true})
	}

	var contentType, text string
	switch format {
	case "html":
		contentType = "text/html"
		prefs := map[string]any{}
		_ = d.UnmarshalJSONField("preferences", &prefs)
		prefix, _ := prefs["headingPrefix"].(string)
		text, err = h.deps.Content.ProsemirrorToHTML(r.Ctx, data, content.HTMLOptions{
			Title: d.GetString("title"), Centered: true, IncludeMermaid: true, HeadingPrefix: prefix,
		})
	case "outline-markdown", "textbundle":
		contentType = "text/markdown"
		text, err = toMarkdown()
	default:
		md, err := toMarkdown()
		if err != nil {
			return err
		}
		return api.OK(r.E, map[string]any{"data": md})
	}
	if err != nil {
		return err
	}

	fileName := urls.Slugify(displayTitle(d.Record))
	storage := files.NewStorage(r.E.App, h.deps.Files.KeyPrefix)

	// An HTML export inlines small images that are referenced once as data
	// URIs. The other attachments go into a zip with the document.
	var external []*core.Record
	inlined := 0
	for _, a := range attachments {
		if err := r.Ctx.Err(); err != nil {
			return err
		}
		if contentType == "text/html" && canInlineImage(text, a, inlined) {
			if buf, err := storage.Read(a.GetString("key")); err == nil && len(buf) <= maxInlineImageSize && inlined+len(buf) <= maxTotalInlineImageSize {
				text = strings.ReplaceAll(text, files.RedirectURL(a.Id), "data:"+a.GetString("contentType")+";base64,"+base64.StdEncoding.EncodeToString(buf))
				inlined += len(buf)
				continue
			}
		}
		external = append(external, a)
	}

	modified := d.GetDateTime("updatedAt").Time()
	if format == "textbundle" {
		root := fileName + ".textbundle"
		used := map[string]bool{}
		return h.streamZip(r, fileName+".textpack", func(z *zipWriter) error {
			for _, a := range external {
				// Attachment.name is the last segment of its key.
				ref := textBundleAssetPath(path.Base(a.GetString("key")), used)
				if err := z.attachment(storage, a, path.Join(root, ref)); err != nil {
					return err
				}
				text = strings.ReplaceAll(text, files.RedirectURL(a.Id), (&url.URL{Path: ref}).EscapedPath())
			}
			if err := z.file(path.Join(root, textBundleInfo), textBundleInfoJSON(h.deps.Files.URL, d.Record), modified); err != nil {
				return err
			}
			return z.file(path.Join(root, textBundleText), []byte(text), modified)
		})
	}

	ext := "md"
	if contentType == "text/html" {
		ext = "html"
	}
	// Without external attachments the document is self-contained and is
	// served as is.
	if len(external) == 0 {
		r.E.Response.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName + "." + ext}))
		return r.E.Blob(http.StatusOK, contentType, []byte(text))
	}
	return h.streamZip(r, fileName+".zip", func(z *zipWriter) error {
		for _, a := range external {
			location := path.Join("attachments", a.Id+extensionFor(a.GetString("contentType")))
			if err := z.attachment(storage, a, location); err != nil {
				return err
			}
			text = strings.ReplaceAll(text, files.RedirectURL(a.Id), location)
		}
		return z.file(fileName+"."+ext, []byte(text), modified)
	})
}

// displayTitle is Document.displayTitle.
func displayTitle(d *core.Record) string {
	if title := d.GetString("title"); title != "" {
		return title
	}
	return "Untitled"
}

// documentAttachments returns the team's attachments that data points at.
func documentAttachments(app core.App, teamID string, data content.Data) ([]*core.Record, error) {
	ids := content.AttachmentIDs(data)
	if len(ids) == 0 {
		return nil, nil
	}
	in := make([]any, len(ids))
	for i, id := range ids {
		in[i] = id
	}
	var recs []*core.Record
	err := app.RecordQuery("attachments").
		AndWhere(dbx.HashExp{"teamId": teamID}).
		AndWhere(dbx.In("id", in...)).
		OrderBy("createdAt", "id").
		All(&recs)
	return recs, err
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

// commonExtensions are the extensions mime-types gives the content types
// attachments usually have, where Go's mime package knows several.
var commonExtensions = map[string]string{
	"image/jpeg": ".jpeg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp",
	"image/svg+xml": ".svg", "application/pdf": ".pdf", "text/plain": ".txt",
	"video/mp4": ".mp4", "video/quicktime": ".mov", "application/zip": ".zip",
	"text/csv": ".csv", "text/html": ".html", "text/markdown": ".md", "application/json": ".json",
}

// extensionFor is mime.extension: the extension of a content type, with its
// dot, or "" when it has none.
func extensionFor(contentType string) string {
	t, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	if ext, ok := commonExtensions[t]; ok {
		return ext
	}
	if exts, _ := mime.ExtensionsByType(t); len(exts) > 0 {
		return exts[0]
	}
	return ""
}

// textBundleAssetPath is TextBundleHelper.assetPath: a name for an asset
// that is safe as a path component and unique within the bundle.
func textBundleAssetPath(name string, used map[string]bool) string {
	serialized := ""
	if name != "" {
		serialized = files.SerializeFilename(path.Base(name))
	}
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
	info, _ := json.MarshalIndent(map[string]any{
		"version":           2,
		"type":              "net.daringfireball.markdown",
		"transient":         false,
		"creatorIdentifier": "com.getoutline.outline",
		"creatorURL":        baseURL,
		"sourceURL":         baseURL + urls.DocumentPath(d.GetString("title"), d.GetString("urlId")),
	}, "", "  ")
	return info
}

// zipWriter writes a zip archive to the response.
type zipWriter struct {
	r *service.Request
	w *zip.Writer
}

// streamZip responds with a zip archive named fileName that build fills.
// Once the response has started, an error can only cut it short.
func (h *handlers) streamZip(r *service.Request, fileName string, build func(z *zipWriter) error) error {
	hdr := r.E.Response.Header()
	hdr.Set("Content-Type", "application/zip")
	hdr.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName}))
	r.E.Response.WriteHeader(http.StatusOK)
	z := &zipWriter{r: r, w: zip.NewWriter(r.E.Response)}
	err := build(z)
	if err == nil {
		err = z.w.Close()
	}
	if err != nil {
		r.E.App.Logger().Error("Failed to write the export", "error", err)
		// Abort the response so the client sees a broken archive rather
		// than a complete one.
		panic(http.ErrAbortHandler)
	}
	return nil
}

func (z *zipWriter) create(name string, modified time.Time) (io.Writer, error) {
	return z.w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modified})
}

// file adds a file with the content.
func (z *zipWriter) file(name string, data []byte, modified time.Time) error {
	w, err := z.create(name, modified)
	if err == nil {
		_, err = w.Write(data)
	}
	return err
}

// attachment adds the attachment's file, which is empty when it is
// missing from storage, as in AttachmentHelper.addToArchive.
func (z *zipWriter) attachment(storage *files.Storage, a *core.Record, name string) error {
	if err := z.r.Ctx.Err(); err != nil {
		return err
	}
	w, err := z.create(name, a.GetDateTime("updatedAt").Time())
	if err != nil {
		return err
	}
	err = storage.Copy(a.GetString("key"), w)
	if errors.Is(err, filesystem.ErrNotFound) || errors.Is(err, files.ErrInvalidKey) {
		z.r.E.App.Logger().Warn("Attachment is missing from storage", "attachmentId", a.Id, "teamId", a.GetString("teamId"))
		return nil
	}
	return err
}
