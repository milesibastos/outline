package imports

// This file is the Markdown importer: MarkdownImportsProcessor and
// MarkdownAPIImportTask (server/queues), which import a zip of markdown
// files, and OKFImportsProcessor and OKFAPIImportTask, which import an OKF
// export the same way.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/records"
)

// markdownImporter is the Markdown importer of a service, whose processor
// and task have the names.
func markdownImporter(service, processor, task string) *Importer {
	return &Importer{
		Service:          service,
		Processor:        processor,
		Task:             task,
		UploadPerPage:    true,
		TasksInput:       archiveTasksInput("Markdown"),
		ProcessBootstrap: markdownBootstrap,
		ProcessPage:      markdownPage,
		Finish: func(ctx context.Context, run *Run) error {
			scratch, err := markdownScratchOf(run.Import)
			if err != nil {
				return err
			}
			return createManifestAttachments(ctx, run, scratch.StorageKey, scratch.Manifest, "Markdown")
		},
	}
}

var (
	mdImporter  = markdownImporter("markdown", "MarkdownImportsProcessor", "MarkdownAPIImportTask")
	okfImporter = markdownImporter("okf", "OKFImportsProcessor", "OKFAPIImportTask")
)

const (
	// maxMarkdownSize is DocumentValidation.maxStateLength, the most bytes
	// of a markdown file that are read.
	maxMarkdownSize = 1500 * 1024

	// maxTitleLength is CollectionValidation.maxNameLength and
	// DocumentValidation.maxTitleLength.
	maxTitleLength = 100

	// fallbackRootTitle is fallbackRootNodeTitle: the root node of the
	// markdown files loose at the top of the archive.
	fallbackRootTitle = "Documents"
)

// markdownScratch is MarkdownImportScratch: the uploaded zip, the
// attachments the bootstrap found in it, and the external id of each
// document by its path in the zip.
type markdownScratch struct {
	StorageKey string            `json:"storageKey"`
	Manifest   []manifestItem    `json:"manifest,omitempty"`
	DocMap     map[string]string `json:"docMap,omitempty"`
}

func markdownScratchOf(imp *core.Record) (markdownScratch, error) {
	var s markdownScratch
	raw := records.JSON(imp, "scratch")
	if raw == nil {
		return s, nil
	}
	return s, json.Unmarshal(raw, &s)
}

// markdownPageItem is MarkdownPageImportTaskInputItem: a markdown file
// with the attachments it references and its descendants, which the tasks
// of the next depth read. The children stay encoded, as each depth only
// passes them on.
type markdownPageItem struct {
	TaskItem
	Title         string            `json:"title"`
	Path          string            `json:"path"`
	MarkdownText  string            `json:"markdownText"`
	AttachmentMap []manifestItem    `json:"attachmentMap"`
	Children      []json.RawMessage `json:"children,omitempty"`
}

// discoveredDoc is DiscoveredDocument: a markdown file or folder of the
// archive, as a document.
type discoveredDoc struct {
	id, title, pathInZip, rootID, parentID, markdown string
	children                                         []*discoveredDoc
}

// discoveredRoot is DiscoveredRootNode: a top folder of the archive, or the
// synthetic node of its loose files. contentFile is the markdown file of
// the same name beside the folder, which holds the node's content.
type discoveredRoot struct {
	id, title   string
	synthetic   bool
	contentFile *zipNode
	children    []*discoveredDoc
}

// markdownBootstrap is MarkdownAPIImportTask.processBootstrap: the folders
// at the top of the zip become the import's root nodes, its other files
// attachments, and the markdown files documents, which tasks read a depth
// at a time.
func markdownBootstrap(ctx context.Context, run *Run) (*Processed, error) {
	scratch, err := markdownScratchOf(run.Import)
	if err != nil {
		return nil, err
	}
	if scratch.StorageKey == "" {
		return nil, errors.New("Markdown import is missing scratch.storageKey")
	}

	// The markdown of each file is read in the one walk of the zip.
	markdownByNode := map[*zipNode]string{}
	var tree *zipNode
	limits := zipLimits{MaxEntries: maxZipEntries, MaxTotalSize: run.Deps.Files.MaxUploadSize(files.PresetWorkspaceImport)}
	err = withStoredFile(ctx, run.Deps.Storage, scratch.StorageKey, func(zipPath string) error {
		var err error
		tree, err = zipTree(zipPath, limits, func(n *zipNode, e *zipEntry) error {
			if !isMarkdownName(n.Name) {
				return nil
			}
			data, err := e.Read(maxMarkdownSize)
			markdownByNode[n] = string(data)
			return err
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	topLevel := tree.Children
	if len(topLevel) == 0 {
		return nil, importError("Could not find valid content in zip file")
	}

	var (
		roots    []*discoveredRoot
		manifest []manifestItem

		// Markdown files loose at the top of the archive, and the folders
		// that hold the children of a loose file of the same name, go into
		// a synthetic root node.
		looseDocs, looseFolders []*zipNode
	)
	hasDestination := run.Import.GetString("outlineCollectionId") != "" || run.Import.GetString("documentId") != ""
	looseByTitle := map[string]*zipNode{}
	for _, n := range topLevel {
		if isMarkdownFile(n) {
			looseByTitle[n.Title] = n
		}
	}
	for _, n := range topLevel {
		if len(n.Children) == 0 {
			if isMarkdownFile(n) {
				looseDocs = append(looseDocs, n)
			} else {
				manifest = append(manifest, newManifestItem(n))
			}
			continue
		}
		if isAttachmentFolder(n) {
			collectAttachments(n, &manifest)
			continue
		}

		// A document export writes "name.md" beside "name/". In a
		// destination they form one document, otherwise the file is the
		// collection's overview.
		contentFile := looseByTitle[n.Title]
		if contentFile != nil && hasDestination {
			looseFolders = append(looseFolders, n)
			continue
		}
		root := &discoveredRoot{id: uuid.NewString(), title: n.Title, contentFile: contentFile}
		roots = append(roots, root)
		collectDocuments(n.Children, root.id, "", &root.children, &manifest, markdownByNode)
	}

	// Folders follow the files, so that merged documents keep the file's
	// path.
	var synthetic []*zipNode
	for _, n := range looseDocs {
		if !slices.ContainsFunc(roots, func(r *discoveredRoot) bool { return r.contentFile == n }) {
			synthetic = append(synthetic, n)
		}
	}
	synthetic = append(synthetic, looseFolders...)
	if len(synthetic) > 0 {
		root := &discoveredRoot{id: uuid.NewString(), title: fallbackRootTitle, synthetic: true}
		roots = append(roots, root)
		collectDocuments(synthetic, root.id, "", &root.children, &manifest, markdownByNode)
	}

	// Links can point at a document at any depth.
	docMap := map[string]string{}
	var mapDocs func(docs []*discoveredDoc)
	mapDocs = func(docs []*discoveredDoc) {
		for _, d := range docs {
			docMap[d.pathInZip] = d.id
			mapDocs(d.children)
		}
	}
	for _, r := range roots {
		if r.contentFile != nil {
			docMap[r.contentFile.PathInZip] = r.id
		}
		mapDocs(r.children)
	}

	// The import's root nodes are its placeholder, which a retried
	// bootstrap keeps, and the root nodes found.
	importRoots, err := rootItems(run.Import)
	if err != nil {
		return nil, err
	}
	placeholder := importRoots[0]
	newRoots := []RootItem{placeholder}
	for _, r := range roots {
		newRoots = append(newRoots, RootItem{ExternalID: r.id, Permission: placeholder.Permission, Synthetic: r.synthetic})
	}
	if err := saveBootstrap(run, newRoots, markdownScratch{StorageKey: scratch.StorageKey, Manifest: manifest, DocMap: docMap}); err != nil {
		return nil, err
	}

	// The root nodes are items of the bootstrap task, the first, so that
	// they are saved before the documents in them.
	var items []TaskItem
	if err := run.Items(&items); err != nil {
		return nil, err
	}
	out := &Processed{Input: []json.RawMessage{mustJSON(items[0])}}
	for _, r := range roots {
		item := markdownPageItem{TaskItem: TaskItem{ExternalID: r.id}, Title: r.title, Path: r.title}
		if r.contentFile != nil {
			item.Path = r.contentFile.PathInZip
			item.MarkdownText = markdownByNode[r.contentFile]
		}
		item.AttachmentMap = referencedAttachments(item.MarkdownText, manifest)
		out.Input = append(out.Input, mustJSON(item))
		page, err := convertMarkdownPage(ctx, run, item, docMap)
		if err != nil {
			return nil, err
		}
		out.Output = append(out.Output, page)

		// Each top document carries its descendants, which the tasks of
		// the next depth read, so that parents are saved first.
		for _, d := range r.children {
			out.Children = append(out.Children, mustJSON(pageItem(d, manifest)))
		}
	}
	return out, nil
}

// pageItem is toPageInput: the document as a page task's input item, with
// its descendants.
func pageItem(d *discoveredDoc, manifest []manifestItem) markdownPageItem {
	item := markdownPageItem{
		TaskItem:      TaskItem{ExternalID: d.id, ParentExternalID: d.parentID, RootExternalID: d.rootID},
		Title:         d.title,
		Path:          d.pathInZip,
		MarkdownText:  d.markdown,
		AttachmentMap: referencedAttachments(d.markdown, manifest),
	}
	for _, c := range d.children {
		item.Children = append(item.Children, mustJSON(pageItem(c, manifest)))
	}
	return item
}

// markdownPage is MarkdownAPIImportTask.processPage: each file of the task
// is converted, and its children are the next tasks.
func markdownPage(ctx context.Context, run *Run) (*Processed, error) {
	scratch, err := markdownScratchOf(run.Import)
	if err != nil {
		return nil, err
	}
	var items []markdownPageItem
	if err := run.Items(&items); err != nil {
		return nil, err
	}
	out := &Processed{}
	for _, item := range items {
		page, err := convertMarkdownPage(ctx, run, item, scratch.DocMap)
		if err != nil {
			return nil, err
		}
		out.Output = append(out.Output, page)
		out.Children = append(out.Children, item.Children...)
	}
	return out, nil
}

// convertMarkdownPage is convertPage: the page's markdown, with its links
// rewritten, as a document. A page without markdown is empty.
func convertMarkdownPage(ctx context.Context, run *Run, item markdownPageItem, docMap map[string]string) (Output, error) {
	out := Output{ExternalID: item.ExternalID, Title: truncateWithEllipsis(item.Title, maxTitleLength), Content: emptyDoc}
	if item.MarkdownText == "" {
		return out, nil
	}
	converted, err := run.Deps.Content.ConvertDocument(ctx, content.ImportFile{
		Data:     []byte(rewriteMarkdown(item, docMap)),
		FileName: path.Base(item.Path),
		MimeType: "text/markdown",
	}, true)
	if err != nil {
		return Output{}, err
	}
	out.Title = truncateWithEllipsis(cmp.Or(converted.Title, item.Title), maxTitleLength)
	out.Icon = converted.Icon
	out.Content = converted.Content
	return out, nil
}

var (
	// placeholderLink is a link that rewriteInternalLinks pointed at a
	// document of the import.
	placeholderLink = regexp.MustCompile(`\[([^\]]+)\]\(<<([^>]+)>>\)`)

	// placeholder is an attachment that rewriteAttachmentPaths found.
	placeholder = regexp.MustCompile(`<<([^>]+)>>`)
)

// rewriteMarkdown is MarkdownAPIImportTask.rewriteMarkdown: links to other
// files of the archive become mentions of their documents, and paths of
// its attachments their redirect URLs.
func rewriteMarkdown(item markdownPageItem, docMap map[string]string) string {
	text := rewriteInternalLinks(item.MarkdownText, item.Path, docMap)
	text = placeholderLink.ReplaceAllStringFunc(text, func(m string) string {
		sub := placeholderLink.FindStringSubmatch(m)
		return fmt.Sprintf("@[%s](mention://%s/document/%s)", sub[1], uuid.NewString(), sub[2])
	})
	text = rewriteAttachmentPaths(text, item.AttachmentMap)
	return placeholder.ReplaceAllStringFunc(text, func(m string) string {
		return files.RedirectURL(placeholder.FindStringSubmatch(m)[1])
	})
}

// referencedAttachments is attachmentsReferencedBy: the attachments whose
// file name the markdown holds.
func referencedAttachments(markdown string, manifest []manifestItem) []manifestItem {
	out := []manifestItem{}
	for _, m := range manifest {
		name := path.Base(m.PathInZip)
		if strings.Contains(markdown, name) || strings.Contains(markdown, encodeURI(name)) {
			out = append(out, m)
		}
	}
	return out
}

// isMarkdownName reports whether the file name is a markdown file's.
func isMarkdownName(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext == ".md" || ext == ".markdown"
}

// isMarkdownFile is isMarkdownFile: a file, not a folder, of markdown.
func isMarkdownFile(n *zipNode) bool {
	return len(n.Children) == 0 && isMarkdownName(n.Name)
}

// isAttachmentFolder is isAttachmentFolder: a folder named attachments, or
// whose files, at any depth, all have an extension and are not markdown.
func isAttachmentFolder(n *zipNode) bool {
	if len(n.Children) == 0 {
		return false
	}
	if strings.ToLower(n.Title) == "attachments" {
		return true
	}
	for _, c := range n.Children {
		if len(c.Children) > 0 {
			if !isAttachmentFolder(c) {
				return false
			}
			continue
		}
		if path.Ext(c.Name) == "" || isMarkdownName(c.Name) {
			return false
		}
	}
	return true
}

// newManifestItem is the manifest item of a file of the archive.
func newManifestItem(n *zipNode) manifestItem {
	return manifestItem{ID: uuid.NewString(), Name: n.Name, PathInZip: n.PathInZip, MimeType: files.ContentTypeByName(n.Name)}
}

// collectAttachments adds every file below the folder to the manifest.
func collectAttachments(n *zipNode, manifest *[]manifestItem) {
	for _, c := range n.Children {
		if len(c.Children) > 0 {
			collectAttachments(c, manifest)
			continue
		}
		*manifest = append(*manifest, newManifestItem(c))
	}
}

// collectDocuments is collectDocumentsAndAttachments: the markdown files
// and folders among children become documents in out, as a tree, and other
// files attachments. A "name.md" beside a "name/" folder is one document,
// with the file's markdown and the folder's contents as children.
func collectDocuments(children []*zipNode, rootID, parentID string, out *[]*discoveredDoc, manifest *[]manifestItem, markdownByNode map[*zipNode]string) {
	byTitle := map[string]*discoveredDoc{}
	for _, d := range *out {
		if _, ok := byTitle[d.title]; !ok {
			byTitle[d.title] = d
		}
	}
	for _, c := range children {
		isFolder := len(c.Children) > 0
		if isFolder && isAttachmentFolder(c) {
			collectAttachments(c, manifest)
			continue
		}
		if !isFolder && !isMarkdownName(c.Name) {
			*manifest = append(*manifest, newManifestItem(c))
			continue
		}
		markdown := ""
		if !isFolder {
			markdown = markdownByNode[c]
		}
		if sibling := byTitle[c.Title]; sibling != nil {
			if sibling.markdown == "" && markdown != "" {
				sibling.markdown = markdown
			}
			if isFolder {
				collectDocuments(c.Children, rootID, sibling.id, &sibling.children, manifest, markdownByNode)
			}
			continue
		}
		d := &discoveredDoc{id: uuid.NewString(), title: c.Title, pathInZip: c.PathInZip, rootID: rootID, parentID: parentID, markdown: markdown}
		*out = append(*out, d)
		byTitle[d.title] = d
		if isFolder {
			collectDocuments(c.Children, rootID, d.id, &d.children, manifest, markdownByNode)
		}
	}
}

// rewriteAttachmentPaths is rewriteAttachmentPaths: the paths of the
// attachments in the markdown become "<<id>>" placeholders. Paths match
// encoded or not, from the archive's root, from a legacy "uploads/" or
// "public/" bucket folder, from an "attachments" folder at any depth, or
// from the file's own folder.
func rewriteAttachmentPaths(markdown string, attachments []manifestItem) string {
	text := markdown
	for _, a := range attachments {
		encoded := encodeURI(a.PathInZip)
		name := path.Base(a.PathInZip)
		ref := "<<" + a.ID + ">>"
		normalized := legacyUploads.ReplaceAllLiteralString(encoded, "uploads/")
		normalized = legacyPublic.ReplaceAllLiteralString(normalized, "public/")
		generic := path.Base(path.Dir(a.PathInZip)) + "/" + encodeURI(name)

		replace := func(pattern string) {
			text = regexp.MustCompile(pattern).ReplaceAllLiteralString(text, ref)
		}
		replace(regexp.QuoteMeta(encoded))
		replace(`\.?/?` + regexp.QuoteMeta(normalized))
		segments := strings.Split(a.PathInZip, "/")
		if i := slices.IndexFunc(segments, func(s string) bool { return strings.ToLower(s) == "attachments" }); i >= 0 {
			replace(`\.?/?` + regexp.QuoteMeta(encodeURI(strings.Join(segments[i:], "/"))))
		}
		replace(`\.?/?` + regexp.QuoteMeta(generic))
	}
	return text
}

var (
	legacyUploads = regexp.MustCompile(`(.*)/uploads/`)
	legacyPublic  = regexp.MustCompile(`(.*)/public/`)
)

// rewriteInternalLinks is rewriteInternalLinks: links to markdown files of
// the archive, relative to the file at documentPath, become "<<id>>"
// placeholders of their documents.
func rewriteInternalLinks(markdown, documentPath string, docMap map[string]string) string {
	base := path.Dir(documentPath)
	return replaceMarkdownLinks(markdown, func(href, _ string) (string, bool) {
		target, err := decodeURI(path.Clean(base + "/" + href))
		if err != nil {
			return "", false
		}
		id, ok := docMap[target]
		if !ok {
			return "", false
		}
		return "<<" + id + ">>", true
	})
}

// markdownLink is a markdown link or image, with the text between its
// parentheses: a destination with an unescaped ")" does not match.
var markdownLink = regexp.MustCompile(`(!?\[[^\]]*\]\()([^)]*)(\))`)

// replaceMarkdownLinks is replaceMarkdownLinks (shared/utils/markdown.ts):
// replace gets the destination and label of every link and image, and
// returns the new destination, or false to keep the link as it is. Angle
// bracketed destinations and link titles are understood.
func replaceMarkdownLinks(text string, replace func(href, label string) (string, bool)) string {
	return markdownLink.ReplaceAllStringFunc(text, func(match string) string {
		sub := markdownLink.FindStringSubmatch(match)
		prefix, target, suffix := sub[1], sub[2], sub[3]
		trimmed := strings.TrimLeftFunc(target, isJSSpace)
		leading := len(target) - len(trimmed)
		trimmed = strings.TrimRightFunc(trimmed, isJSSpace)
		var href, title string
		if strings.HasPrefix(trimmed, "<") {
			end := strings.Index(trimmed, ">")
			if end == -1 {
				return match
			}
			href, title = trimmed[1:end], target[leading+end+1:]
		} else {
			href = trimmed
			if i := strings.IndexFunc(trimmed, isJSSpace); i >= 0 {
				href = trimmed[:i]
			}
			if href == "" {
				return match
			}
			title = target[leading+len(href):]
		}
		label := strings.TrimPrefix(strings.TrimPrefix(prefix, "!"), "[")
		label = label[:len(label)-2]
		replacement, ok := replace(href, label)
		if !ok {
			return match
		}
		return prefix + replacement + title + suffix
	})
}

// isJSSpace is JavaScript's \s.
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// uriUnreserved are the characters, besides letters and digits, that
// encodeURI keeps.
const uriUnreserved = ";,/?:@&=+$-_.!~*'()#"

// encodeURI is JavaScript's encodeURI.
func encodeURI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < utf8.RuneSelf && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(uriUnreserved, c) >= 0) {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// uriReserved are the characters whose escapes decodeURI keeps.
const uriReserved = ";/?:@&=+$,#"

// decodeURI is JavaScript's decodeURI: escapes of UTF-8 are decoded, apart
// from those of reserved characters. A malformed escape is an error.
func decodeURI(s string) (string, error) {
	if !strings.Contains(s, "%") {
		return s, nil
	}
	malformed := errors.New("URI malformed")
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '%' {
			b.WriteByte(s[i])
			i++
			continue
		}
		readByte := func(at int) (byte, bool) {
			if at+3 > len(s) || s[at] != '%' {
				return 0, false
			}
			var v byte
			for _, h := range s[at+1 : at+3] {
				switch {
				case h >= '0' && h <= '9':
					v = v<<4 | byte(h-'0')
				case h >= 'a' && h <= 'f':
					v = v<<4 | byte(h-'a'+10)
				case h >= 'A' && h <= 'F':
					v = v<<4 | byte(h-'A'+10)
				default:
					return 0, false
				}
			}
			return v, true
		}
		first, ok := readByte(i)
		if !ok {
			return "", malformed
		}
		if first < utf8.RuneSelf {
			if strings.IndexByte(uriReserved, first) >= 0 {
				b.WriteString(s[i : i+3])
			} else {
				b.WriteByte(first)
			}
			i += 3
			continue
		}
		var n int
		switch {
		case first&0xe0 == 0xc0:
			n = 2
		case first&0xf0 == 0xe0:
			n = 3
		case first&0xf8 == 0xf0:
			n = 4
		default:
			return "", malformed
		}
		buf := []byte{first}
		for k := 1; k < n; k++ {
			next, ok := readByte(i + 3*k)
			if !ok {
				return "", malformed
			}
			buf = append(buf, next)
		}
		if !utf8.Valid(buf) {
			return "", malformed
		}
		b.Write(buf)
		i += 3 * n
	}
	return b.String(), nil
}
