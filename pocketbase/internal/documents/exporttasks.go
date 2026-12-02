package documents

// This file is ExportDocumentTreeTask with ExportMarkdownZipTask,
// ExportHTMLZipTask and ExportTextBundleZipTask (server/queues/tasks): the
// writers of those formats for fileoperations.RegisterTasks.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// ExportWriters returns the writers of the exports that write a document
// tree, by format.
func ExportWriters(deps service.Deps) map[string]fileoperations.ExportWriter {
	writers := map[string]fileoperations.ExportWriter{}
	for _, format := range []string{"html", "outline-markdown", "textbundle"} {
		writers[format] = func(ctx context.Context, app core.App, op, user *core.Record, w io.Writer) error {
			return exportTree(ctx, app, deps, op, user, format, w)
		}
	}
	return writers
}

// exportOptions are the options of an export that ExportTask reads.
type exportOptions struct {
	IncludeAttachments *bool `json:"includeAttachments"`
	IncludePrivate     bool  `json:"includePrivate"`
}

// exportTree is ExportTask.loadDataAndExport with ExportDocumentTreeTask:
// it writes the operation's document with its children, or its
// collections, to w as a zip.
func exportTree(ctx context.Context, app core.App, deps service.Deps, op, user *core.Record, format string, w io.Writer) error {
	var opts exportOptions
	_ = op.UnmarshalJSONField("options", &opts)
	t := &treeExport{
		ctx: ctx, app: app, deps: deps, format: format,
		includeAttachments: opts.IncludeAttachments == nil || *opts.IncludeAttachments,
		byURL:              map[string]string{}, inUse: map[string]bool{},
	}

	if documentID := op.GetString("documentId"); documentID != "" {
		d, err := Find(app, documentID, false)
		if err != nil {
			return err
		}
		if d == nil {
			return fmt.Errorf("document %s not found", documentID)
		}
		c, err := records.FindByPk(app, "collections", d.GetString("outlineCollectionId"), false)
		if err != nil {
			return err
		}
		var node *Node
		if c != nil {
			node = documentTree(c, d.Id)
		}
		if node == nil {
			return errors.New("Document not found in collection tree")
		}
		root := files.SerializeFilename(displayTitle(d))
		t.add(d.Id, urls.DocumentPath(d.GetString("title"), d.GetString("urlId")), root+"."+t.extension())
		t.addTree(node.Children, root)
		return t.write(w)
	}

	// Only an export that asked for attachments is checked, as Outline
	// checks the option without its default.
	maxSize := deps.Files.ExportMaxSize
	if op.GetString("outlineCollectionId") == "" && opts.IncludeAttachments != nil && *opts.IncludeAttachments && maxSize > 0 {
		var total struct {
			Total int64 `db:"total"`
		}
		err := app.DB().NewQuery("SELECT COALESCE(SUM(size), 0) AS total FROM attachments WHERE teamId = {:team}").
			Bind(dbx.Params{"team": user.GetString("teamId")}).One(&total)
		if err != nil {
			return err
		}
		if total.Total > maxSize {
			return api.ValidationError("%s of attachments in workspace is larger than maximum export size of %s.",
				files.HumanBytes(total.Total), files.HumanBytes(maxSize))
		}
	}

	q := app.RecordQuery("collections").
		AndWhere(dbx.HashExp{"teamId": user.GetString("teamId"), "deletedAt": ""}).
		OrderBy("createdAt ASC")
	if !opts.IncludePrivate {
		q.AndWhere(dbx.NewExp("permission != ''"))
	}
	if collectionID := op.GetString("outlineCollectionId"); collectionID != "" {
		// Only the owner can export a personal collection.
		q.AndWhere(dbx.HashExp{"id": collectionID}).AndWhere(dbx.In("ownerId", "", user.Id))
	} else {
		// A workspace export never includes personal collections.
		q.AndWhere(dbx.HashExp{"archivedAt": "", "ownerId": ""})
	}
	var collections []*core.Record
	if err := q.All(&collections); err != nil {
		return err
	}

	roots := map[string]bool{}
	for _, c := range collections {
		nodes := structureOf(c)
		if len(nodes) == 0 {
			continue
		}
		name := files.SerializeFilename(c.GetString("name"))
		root := uniqueName(name, name, "", roots)
		roots[root] = true
		t.addTree(nodes, root)
	}
	return t.write(w)
}

// exportEntry is a document of the archive and its path.
type exportEntry struct{ id, path string }

// treeExport is ExportDocumentTreeTask writing one archive.
type treeExport struct {
	ctx                context.Context
	app                core.App
	deps               service.Deps
	format             string
	includeAttachments bool

	// docs are the archive's documents in order. byURL maps the urls
	// links use to their paths, and inUse holds the paths taken: together
	// they are Outline's path map.
	docs  []exportEntry
	byURL map[string]string
	inUse map[string]bool
}

// add adds the document at p, which links reach by url.
func (t *treeExport) add(id, url, p string) {
	t.docs = append(t.docs, exportEntry{id, p})
	t.byURL[url] = p
	t.inUse[p] = true
}

// extension is the extension of a document's entry. A TextBundle entry is
// a directory.
func (t *treeExport) extension() string {
	switch t.format {
	case "html":
		return "html"
	case "textbundle":
		return "textbundle"
	}
	return "md"
}

// addTree is addDocumentTreeToPathMap: it gives each document a path
// under root that no other document has, its children under a directory
// named after it.
func (t *treeExport) addTree(nodes []Node, root string) {
	ext := "." + t.extension()
	for _, n := range nodes {
		title := files.SerializeFilename(n.Title)
		if title == "" {
			title = "Untitled"
		}
		p := uniqueName(path.Join(root, title+ext), path.Join(root, title), ext, t.inUse)
		t.add(n.ID, n.URL, p)

		// Imported documents link to others as /doc/<id>.
		t.byURL["/doc/"+n.ID] = p
		if len(n.Children) > 0 {
			t.addTree(n.Children, path.Join(root, title))
		}
	}
}

// write is ZipHelper.toTmpFile with addDocumentsToArchive.
func (t *treeExport) write(w io.Writer) error {
	z := files.NewArchive(t.ctx, w, t.deps.Storage, t.app.Logger())
	for _, doc := range t.docs {
		if err := t.addDocument(z, doc.id, doc.path); err != nil {
			return err
		}
	}
	return z.Close()
}

// internalLink matches links to documents, as ExportDocumentTreeTask does.
var internalLink = regexp.MustCompile(`/doc/(?:[0-9a-zA-Z-_~]*-)?([a-zA-Z0-9]{10,15})`)

// addDocument is processDocument: it adds the document at pathInZip with
// its attachments, and points its links to exported documents at their
// entries.
func (t *treeExport) addDocument(z *files.Archive, id, pathInZip string) error {
	d, err := Find(t.app, id, false)
	if err != nil || d == nil {
		return err
	}
	data, err := content.DocumentData(t.ctx, t.deps.Content, storedContent(d), d.GetString("state"), d.GetString("text"))
	if err != nil {
		return err
	}
	var attachments []*core.Record
	if t.includeAttachments {
		if attachments, err = files.FindAttachments(t.app, d.GetString("teamId"), content.AttachmentIDs(data)); err != nil {
			return err
		}
	}
	var text string
	if t.format == "html" {
		text, err = documentHTML(t.ctx, t.deps.Content, d, data, false)
	} else {
		text, err = documentMarkdown(t.ctx, t.deps.Content, d, data)
	}
	if err != nil {
		return err
	}

	// A TextBundle is a directory, with the text and assets inside it.
	textBundle := t.format == "textbundle"
	textPath := pathInZip
	if textBundle {
		textPath = path.Join(pathInZip, textBundleText)
	}
	usedAssets := map[string]bool{}
	inlined := 0

	// Each attachment replaces its own URL, so the replacements are made
	// together at the end.
	var replacements []string
	for _, a := range attachments {
		key := a.GetString("key")
		if key == "" || strings.HasSuffix(key, "/") {
			t.app.Logger().Warn("Skipping attachment with invalid key", "attachmentId", a.Id, "teamId", a.GetString("teamId"), "key", key)
			continue
		}
		redirect := files.RedirectURL(a.Id)

		// Small images referenced once are inlined in HTML.
		if t.format == "html" {
			if uri, size, ok := inlineImage(t.ctx, t.deps.Storage, text, a, inlined); ok {
				replacements = append(replacements, redirect, uri)
				inlined += size
				continue
			}
		}

		// A TextBundle keeps its assets in its own folder, referenced
		// relative to the text file.
		ref, entry := key, path.Join(path.Dir(pathInZip), key)
		if textBundle {
			ref = textBundleAssetPath(files.AttachmentName(a), usedAssets)
			entry = path.Join(pathInZip, ref)
		}
		if err := z.Attachment(a, entry); err != nil {
			return err
		}
		replacements = append(replacements, redirect, urls.EncodeURI(ref))
	}
	text = strings.NewReplacer(replacements...).Replace(text)

	for _, link := range internalLink.FindAllString(text, -1) {
		target, ok := t.byURL[link]
		if !ok {
			continue
		}
		rel := relativePath(textPath, target)
		if strings.HasPrefix(rel, ".") {
			text = strings.Replace(text, link, urls.EncodeURI(rel[1:]), 1)
		}
	}

	modified := d.GetDateTime("updatedAt").Time()
	if textBundle {
		if err := z.File(path.Join(pathInZip, textBundleInfo), textBundleInfoJSON(t.deps.Files.URL, d), modified); err != nil {
			return err
		}
	}
	comment, _ := json.Marshal(map[string]any{
		"createdAt": present.Time(d.GetDateTime("createdAt")),
		"updatedAt": present.Time(d.GetDateTime("updatedAt")),
	})
	return z.FileWithComment(textPath, []byte(text), modified, string(comment))
}

// relativePath is Node's path.relative for two relative paths: "" for the
// same path.
func relativePath(from, to string) string {
	rel, err := filepath.Rel(from, to)
	if err != nil || rel == "." {
		return ""
	}
	return filepath.ToSlash(rel)
}
