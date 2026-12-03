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

	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// markdownImporter is the Markdown importer of a service, whose processor
// and task have the names, with the task's hooks.
func markdownImporter(service, processor, task string, hooks markdownHooks) *Importer {
	return &Importer{
		Service:          service,
		Processor:        processor,
		Task:             task,
		UploadPerPage:    true,
		TasksInput:       archiveTasksInput("Markdown"),
		ProcessBootstrap: hooks.bootstrap,
		ProcessPage:      hooks.page,
		Finish:           archiveFinish("Markdown"),
	}
}

// markdownHooks are the methods of MarkdownAPIImportTask that the importers
// of other sources override. The zero value is the Markdown importer's.
type markdownHooks struct {
	// keepHeading is the reverse of shouldExtractTitleFromHeading: a
	// leading heading stays in the body, and the file name is the title.
	keepHeading bool

	// rootNodes is resolveCollectionRootNodes: the nodes of the archive's
	// top level that are imported as collections.
	rootNodes func(topLevel []*zipNode) []*zipNode

	// linkResolver gives a page's resolveLinkedDocument: the external id of
	// the document that a link to no file of the archive points at.
	linkResolver func(docMap map[string]string) linkResolver

	// transform is transformDocument, as a ConvertOptions.Transform.
	transform string
}

// linkResolver resolves the destination and label of a link to the
// external id of a document of the import.
type linkResolver func(href, label string) (string, bool)

var (
	mdImporter  = markdownImporter("markdown", "MarkdownImportsProcessor", "MarkdownAPIImportTask", markdownHooks{})
	okfImporter = markdownImporter("okf", "OKFImportsProcessor", "OKFAPIImportTask", markdownHooks{})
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

// markdownScratch is MarkdownImportScratch: the archive's scratch, and the
// external id of each document by its path in the zip.
type markdownScratch struct {
	archiveScratch
	DocMap map[string]string `json:"docMap,omitempty"`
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

// markdownPageTree is a markdownPageItem with its descendants decoded, so
// that the bootstrap encodes each of them once.
type markdownPageTree struct {
	markdownPageItem
	Children []markdownPageTree `json:"children,omitempty"`
}

// discoveredDoc is DiscoveredDocument: a markdown file or folder of the
// archive, as a document. folder is set while the document has only a
// folder's path, before the file of the same name is found.
type discoveredDoc struct {
	id, title, pathInZip, rootID, parentID, markdown string
	folder                                           bool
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

// bootstrap is MarkdownAPIImportTask.processBootstrap: the folders
// at the top of the zip become the import's root nodes, its other files
// attachments, and the markdown files documents, which tasks read a depth
// at a time.
func (h markdownHooks) bootstrap(ctx context.Context, run *Run) (*Processed, error) {
	scratch, err := scratchOf[markdownScratch](run.Import)
	if err != nil {
		return nil, err
	}
	if scratch.StorageKey == "" {
		return nil, errors.New("Markdown import is missing scratch.storageKey")
	}

	// The markdown of each file is read in the one walk of the zip.
	d := discovery{markdown: map[*zipNode]string{}}
	var tree *zipNode
	limits := zipLimits{MaxEntries: maxZipEntries, MaxTotalSize: run.Deps.Files.MaxUploadSize(files.PresetWorkspaceImport)}
	err = withStoredFile(ctx, run.Deps.Storage, scratch.StorageKey, func(zipPath string) error {
		var err error
		tree, err = zipTree(zipPath, limits, func(n *zipNode, e *zipEntry) error {
			if !isMarkdownName(n.Name) {
				return nil
			}
			data, err := e.Read(maxMarkdownSize)
			d.markdown[n] = string(data)
			return err
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	topLevel := tree.Children
	if h.rootNodes != nil {
		topLevel = h.rootNodes(topLevel)
	}
	if len(topLevel) == 0 {
		return nil, importError("Could not find valid content in zip file")
	}
	hasDestination := run.Import.GetString("outlineCollectionId") != "" || run.Import.GetString("documentId") != ""
	roots := d.discoverRoots(topLevel, hasDestination)
	docMap := documentPaths(roots)

	// The import's root nodes are its placeholder, which a retried
	// bootstrap keeps, and the root nodes found.
	importRoots, err := rootItems(run.Import)
	if err != nil {
		return nil, err
	}
	newRoots := []RootItem{importRoots[0]}
	for _, r := range roots {
		newRoots = append(newRoots, RootItem{ExternalID: r.id, Permission: importRoots[0].Permission, Synthetic: r.synthetic})
	}
	scratch = markdownScratch{archiveScratch{StorageKey: scratch.StorageKey, Manifest: d.manifest}, docMap}
	if err := saveBootstrap(run, newRoots, scratch); err != nil {
		return nil, err
	}

	// The root nodes are items of the bootstrap task, the first, so that
	// they are saved before the documents in them.
	var items []TaskItem
	if err := run.Items(&items); err != nil {
		return nil, err
	}
	attachments, pages := newAttachmentIndex(d.manifest), h.pages(run, docMap)
	out := &Processed{Input: []json.RawMessage{mustJSON(items[0])}}
	for _, r := range roots {
		item := markdownPageItem{TaskItem: TaskItem{ExternalID: r.id}, Title: r.title, Path: r.title}
		if r.contentFile != nil {
			item.Path = r.contentFile.PathInZip
			item.MarkdownText = d.markdown[r.contentFile]
		}
		item.AttachmentMap = attachments.referencedBy(item.MarkdownText)
		out.Input = append(out.Input, mustJSON(item))
		page, err := pages.convert(ctx, item)
		if err != nil {
			return nil, err
		}
		out.Output = append(out.Output, page)

		// Each top document carries its descendants, which the tasks of
		// the next depth read, so that parents are saved first.
		for _, c := range r.children {
			out.Children = append(out.Children, mustJSON(pageTree(c, attachments)))
		}
	}
	return out, nil
}

// discovery is what the walk of an archive's tree found: its attachments,
// and the markdown of its files.
type discovery struct {
	manifest []manifestItem
	markdown map[*zipNode]string
}

// discoverRoots sorts the top level of the archive into root nodes and
// attachments. Markdown files loose at the top, and the folders that hold
// the children of a loose file of the same name in a destination, go into
// a synthetic root node.
func (d *discovery) discoverRoots(topLevel []*zipNode, hasDestination bool) []*discoveredRoot {
	var (
		roots                   []*discoveredRoot
		looseDocs, looseFolders []*zipNode
		contentFiles            = map[*zipNode]bool{}
	)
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
				d.addAttachment(n)
			}
			continue
		}
		if isAttachmentFolder(n) {
			d.collectAttachments(n)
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
		if contentFile != nil {
			contentFiles[contentFile] = true
		}
		root := &discoveredRoot{id: uuid.NewString(), title: n.Title, contentFile: contentFile}
		roots = append(roots, root)
		d.collectDocuments(n.Children, root.id, "", &root.children)
	}

	// Folders follow the files, so that merged documents keep the file's
	// path.
	var synthetic []*zipNode
	for _, n := range looseDocs {
		if !contentFiles[n] {
			synthetic = append(synthetic, n)
		}
	}
	synthetic = append(synthetic, looseFolders...)
	if len(synthetic) > 0 {
		root := &discoveredRoot{id: uuid.NewString(), title: fallbackRootTitle, synthetic: true}
		roots = append(roots, root)
		d.collectDocuments(synthetic, root.id, "", &root.children)
	}
	return roots
}

// documentPaths is the external id of each document by its path in the
// zip, as links can point at a document at any depth.
func documentPaths(roots []*discoveredRoot) map[string]string {
	docMap := map[string]string{}
	for _, r := range roots {
		if r.contentFile != nil {
			docMap[r.contentFile.PathInZip] = r.id
		}
		addDocumentPaths(docMap, r.children)
	}
	return docMap
}

func addDocumentPaths(docMap map[string]string, docs []*discoveredDoc) {
	for _, d := range docs {
		docMap[d.pathInZip] = d.id
		addDocumentPaths(docMap, d.children)
	}
}

// pageTree is toPageInput: the document as a page task's input item, with
// its descendants.
func pageTree(d *discoveredDoc, attachments attachmentIndex) markdownPageTree {
	item := markdownPageTree{markdownPageItem: markdownPageItem{
		TaskItem:      TaskItem{ExternalID: d.id, ParentExternalID: d.parentID, RootExternalID: d.rootID},
		Title:         d.title,
		Path:          d.pathInZip,
		MarkdownText:  d.markdown,
		AttachmentMap: attachments.referencedBy(d.markdown),
	}}
	for _, c := range d.children {
		item.Children = append(item.Children, pageTree(c, attachments))
	}
	return item
}

// page is MarkdownAPIImportTask.processPage: each file of the task
// is converted, and its children are the next tasks.
func (h markdownHooks) page(ctx context.Context, run *Run) (*Processed, error) {
	// Pages only need the document paths, not the manifest.
	scratch, err := scratchOf[struct {
		DocMap map[string]string `json:"docMap"`
	}](run.Import)
	if err != nil {
		return nil, err
	}
	var items []markdownPageItem
	if err := run.Items(&items); err != nil {
		return nil, err
	}
	out, pages := &Processed{}, h.pages(run, scratch.DocMap)
	for _, item := range items {
		page, err := pages.convert(ctx, item)
		if err != nil {
			return nil, err
		}
		out.Output = append(out.Output, page)
		out.Children = append(out.Children, item.Children...)
	}
	return out, nil
}

// pageConverter converts the pages of a task, whose links point at the
// documents of docMap.
type pageConverter struct {
	markdownHooks
	run     *Run
	docMap  map[string]string
	resolve linkResolver
}

func (h markdownHooks) pages(run *Run, docMap map[string]string) *pageConverter {
	c := &pageConverter{markdownHooks: h, run: run, docMap: docMap}
	if h.linkResolver != nil {
		c.resolve = h.linkResolver(docMap)
	}
	return c
}

// convert is convertPage: the page's markdown, with its links rewritten,
// as a document. A page without markdown is empty.
func (c *pageConverter) convert(ctx context.Context, item markdownPageItem) (Output, error) {
	out := Output{ExternalID: item.ExternalID, Title: truncateWithEllipsis(item.Title, maxTitleLength), Content: content.Empty}
	if item.MarkdownText == "" {
		return out, nil
	}
	converted, err := c.run.Deps.Content.ConvertDocument(ctx, content.ImportFile{
		Data:     []byte(c.rewriteMarkdown(item)),
		FileName: path.Base(item.Path),
		MimeType: "text/markdown",
	}, content.ConvertOptions{ExtractTitle: !c.keepHeading, Transform: c.transform})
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
	// document of the import, with the link's title if it has one.
	placeholderLink = regexp.MustCompile(`\[([^\]]+)\]\(<<([^<>]+)>>[^)]*\)`)

	// attachmentRef is an attachment that rewriteAttachmentPaths found. The
	// id holds no "<", so that a "<<" of the text itself does not hide a
	// placeholder after it.
	attachmentRef = regexp.MustCompile(`<<([^<>]+)>>`)
)

// rewriteMarkdown is MarkdownAPIImportTask.rewriteMarkdown: links to other
// files of the archive become mentions of their documents, and paths of
// its attachments their redirect URLs. Only the placeholders this page's
// rewrites made are replaced, so that text such as "a << b >> c" is kept.
func (c *pageConverter) rewriteMarkdown(item markdownPageItem) string {
	text, linked := linkDocuments(item.MarkdownText, item.Path, c.docMap, c.resolve)
	text = replaceSubmatches(placeholderLink, text, func(sub []string) string {
		if !linked[sub[2]] {
			return sub[0]
		}
		return fmt.Sprintf("@[%s](mention://%s/document/%s)", sub[1], uuid.NewString(), sub[2])
	})
	text = rewriteAttachmentPaths(text, item.AttachmentMap)

	// A link without a label stays a placeholder, which becomes a redirect
	// URL as it does in Outline.
	placeholders := linked
	for _, a := range item.AttachmentMap {
		placeholders[a.ID] = true
	}
	return replaceSubmatches(attachmentRef, text, func(sub []string) string {
		if !placeholders[sub[1]] {
			return sub[0]
		}
		return files.RedirectURL(sub[1])
	})
}

// replaceSubmatches is re.ReplaceAllStringFunc with the submatches of each
// match.
func replaceSubmatches(re *regexp.Regexp, text string, replace func(sub []string) string) string {
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		sub := make([]string, len(m)/2)
		for i := range sub {
			if m[2*i] >= 0 {
				sub[i] = text[m[2*i]:m[2*i+1]]
			}
		}
		b.WriteString(text[last:m[0]])
		b.WriteString(replace(sub))
		last = m[1]
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// attachmentIndex is the manifest with the file name of each attachment,
// plain and encoded, which attachmentsReferencedBy looks for.
type attachmentIndex []struct {
	item          manifestItem
	name, encoded string
}

func newAttachmentIndex(manifest []manifestItem) attachmentIndex {
	out := make(attachmentIndex, len(manifest))
	for i, m := range manifest {
		out[i].item, out[i].name = m, path.Base(m.PathInZip)
		out[i].encoded = urls.EncodeURI(out[i].name)
	}
	return out
}

// referencedBy is attachmentsReferencedBy: the attachments whose file name
// the markdown holds.
func (idx attachmentIndex) referencedBy(markdown string) []manifestItem {
	out := []manifestItem{}
	for _, a := range idx {
		if strings.Contains(markdown, a.name) || strings.Contains(markdown, a.encoded) {
			out = append(out, a.item)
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

// addAttachment adds a file of the archive to the manifest.
func (d *discovery) addAttachment(n *zipNode) {
	d.manifest = append(d.manifest, manifestItem{ID: uuid.NewString(), Name: n.Name, PathInZip: n.PathInZip, MimeType: files.ContentTypeByName(n.Name)})
}

// collectAttachments adds every file below the folder to the manifest.
func (d *discovery) collectAttachments(n *zipNode) {
	for _, c := range n.Children {
		if len(c.Children) > 0 {
			d.collectAttachments(c)
			continue
		}
		d.addAttachment(c)
	}
}

// collectDocuments is collectDocumentsAndAttachments: the markdown files
// and folders among children become documents in out, as a tree, and other
// files attachments. A "name.md" beside a "name/" folder is one document,
// with the file's markdown and the folder's contents as children.
func (d *discovery) collectDocuments(children []*zipNode, rootID, parentID string, out *[]*discoveredDoc) {
	byTitle := map[string]*discoveredDoc{}
	for _, doc := range *out {
		if _, ok := byTitle[doc.title]; !ok {
			byTitle[doc.title] = doc
		}
	}
	for _, c := range children {
		isFolder := len(c.Children) > 0
		if isFolder && isAttachmentFolder(c) {
			d.collectAttachments(c)
			continue
		}
		if !isFolder && !isMarkdownName(c.Name) {
			d.addAttachment(c)
			continue
		}
		markdown := ""
		if !isFolder {
			markdown = d.markdown[c]
		}
		if sibling := byTitle[c.Title]; sibling != nil {
			if sibling.markdown == "" && markdown != "" {
				sibling.markdown = markdown
			}

			// A folder that comes before its file takes the file's path,
			// which links point at, as when the file comes first.
			if !isFolder && sibling.folder {
				sibling.pathInZip, sibling.folder = c.PathInZip, false
			}
			if isFolder {
				d.collectDocuments(c.Children, rootID, sibling.id, &sibling.children)
			}
			continue
		}
		doc := &discoveredDoc{id: uuid.NewString(), title: c.Title, pathInZip: c.PathInZip, rootID: rootID, parentID: parentID, markdown: markdown, folder: isFolder}
		*out = append(*out, doc)
		byTitle[doc.title] = doc
		if isFolder {
			d.collectDocuments(c.Children, rootID, doc.id, &doc.children)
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
		encoded := urls.EncodeURI(a.PathInZip)
		ref := "<<" + a.ID + ">>"
		text = strings.ReplaceAll(text, encoded, ref)

		normalized := legacyUploads.ReplaceAllLiteralString(encoded, "uploads/")
		normalized = legacyPublic.ReplaceAllLiteralString(normalized, "public/")
		suffixes := []string{normalized}
		segments := strings.Split(a.PathInZip, "/")
		if i := slices.IndexFunc(segments, func(s string) bool { return strings.ToLower(s) == "attachments" }); i >= 0 {
			suffixes = append(suffixes, urls.EncodeURI(strings.Join(segments[i:], "/")))
		}
		suffixes = append(suffixes, path.Base(path.Dir(a.PathInZip))+"/"+urls.EncodeURI(path.Base(a.PathInZip)))
		for _, suffix := range suffixes {
			// Most paths are not in the text, which is cheaper to find out
			// than to compile the pattern.
			if strings.Contains(text, suffix) {
				text = regexp.MustCompile(`\.?/?`+regexp.QuoteMeta(suffix)).ReplaceAllLiteralString(text, ref)
			}
		}
	}
	return text
}

var (
	legacyUploads = regexp.MustCompile(`(.*)/uploads/`)
	legacyPublic  = regexp.MustCompile(`(.*)/public/`)
)

// rewriteInternalLinks is rewriteInternalLinks: links to markdown files of
// the archive, relative to the file at documentPath, become "<<id>>"
// placeholders of their documents. resolve, when given, resolves the other
// links.
func rewriteInternalLinks(markdown, documentPath string, docMap map[string]string, resolve linkResolver) string {
	text, _ := linkDocuments(markdown, documentPath, docMap, resolve)
	return text
}

// linkDocuments is rewriteInternalLinks, which also returns the ids of the
// documents it linked. Only the links are decoded: documentPath is a path
// of the zip, as the keys of docMap are, so a "%" in it is kept.
func linkDocuments(markdown, documentPath string, docMap map[string]string, resolve linkResolver) (string, map[string]bool) {
	base := strings.ReplaceAll(path.Dir(documentPath), "%", "%25")
	linked := map[string]bool{}
	text := replaceMarkdownLinks(markdown, func(href, label string) (string, bool) {
		target, err := urls.DecodeURI(path.Clean(base + "/" + href))
		id, ok := docMap[target]
		ok = ok && err == nil
		if !ok && resolve != nil {
			id, ok = resolve(href, label)
		}
		if !ok {
			return "", false
		}
		linked[id] = true
		return "<<" + id + ">>", true
	})
	return text, linked
}

// markdownLink is a markdown link or image, with its label and the text
// between its parentheses: a destination with an unescaped ")" does not
// match.
var markdownLink = regexp.MustCompile(`(!?\[([^\]]*)\]\()([^)]*)(\))`)

// replaceMarkdownLinks is replaceMarkdownLinks (shared/utils/markdown.ts):
// replace gets the destination and label of every link and image, and
// returns the new destination, or false to keep the link as it is. Angle
// bracketed destinations and link titles are understood.
func replaceMarkdownLinks(text string, replace func(href, label string) (string, bool)) string {
	return replaceSubmatches(markdownLink, text, func(sub []string) string {
		prefix, label, target, suffix := sub[1], sub[2], sub[3], sub[4]
		trimmed := strings.TrimLeftFunc(target, urls.IsJSSpace)
		leading := len(target) - len(trimmed)
		trimmed = strings.TrimRightFunc(trimmed, urls.IsJSSpace)
		var href, title string
		if strings.HasPrefix(trimmed, "<") {
			end := strings.Index(trimmed, ">")
			if end == -1 {
				return sub[0]
			}
			href, title = trimmed[1:end], target[leading+end+1:]
		} else {
			href = trimmed
			if i := strings.IndexFunc(trimmed, urls.IsJSSpace); i >= 0 {
				href = trimmed[:i]
			}
			if href == "" {
				return sub[0]
			}
			title = target[leading+len(href):]
		}
		replacement, ok := replace(href, label)
		if !ok {
			return sub[0]
		}
		return prefix + replacement + title + suffix
	})
}
