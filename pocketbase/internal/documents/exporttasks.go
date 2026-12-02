package documents

// This file is FileOperationCreatedProcessor, ExportTask and
// ExportDocumentTreeTask with the Markdown, HTML and TextBundle zip exports
// (server/queues/processors and server/queues/tasks).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// ExportTasks are the tasks FileOperationCreatedProcessor schedules for an
// export, by format. The JSON and OKF tasks have no handler yet, so their
// jobs wait in the queue until one is registered.
var ExportTasks = map[string]string{
	"html":             "ExportHTMLZipTask",
	"outline-markdown": "ExportMarkdownZipTask",
	"okf":              "ExportOKFZipTask",
	"textbundle":       "ExportTextBundleZipTask",
	"json":             "ExportJSONTask",
}

// ExportProps is the payload of an export task.
type ExportProps struct {
	FileOperationID string `json:"fileOperationId"`
}

// exportCompleted is NotificationEventType.ExportCompleted, which users are
// subscribed to unless they turned it off.
const exportCompleted = "emails.export_completed"

// registerExportTasks registers FileOperationCreatedProcessor and the
// export tasks that write a document tree.
func registerExportTasks(q *jobs.Queue, deps service.Deps) {
	q.Processor("FileOperationCreatedProcessor", []string{"fileOperations.create"}, func(_ context.Context, app core.App, ev events.Event) error {
		op, err := app.FindRecordById(fileoperations.Collection, ev.ModelID)
		if err != nil {
			return err
		}

		// Imports no longer go through file operations, so only exports
		// are dispatched.
		task, ok := ExportTasks[op.GetString("format")]
		if op.GetString("type") != "export" || !ok {
			return nil
		}
		return q.EnqueueWith(app, task, ExportProps{FileOperationID: op.Id}, jobs.Options{Key: "export:" + op.Id})
	})

	e := &exporter{deps: deps, maxSize: maximumExportSize()}
	for _, format := range []string{"html", "outline-markdown", "textbundle"} {
		jobs.Define(q, ExportTasks[format], jobs.TaskOptions{Priority: jobs.PriorityBackground, MaxAttempts: 1},
			func(ctx context.Context, app core.App, props ExportProps) error {
				return e.perform(ctx, app, props.FileOperationID, format)
			})
	}
}

// maximumExportSize is MAXIMUM_EXPORT_SIZE, the most bytes of attachments
// a workspace export may include. Outline defaults it to the machine's
// memory; here there is no limit unless it is set.
func maximumExportSize() int64 {
	n, _ := strconv.ParseInt(os.Getenv("MAXIMUM_EXPORT_SIZE"), 10, 64)
	return n
}

// exporter runs ExportTask.
type exporter struct {
	deps    service.Deps
	maxSize int64
}

// perform is ExportTask.perform: it writes the export to a temporary file,
// stores it at the operation's key, and notifies the user, updating the
// operation's state on the way. A failure marks the operation as failed
// and fails the job.
func (e *exporter) perform(ctx context.Context, app core.App, id, format string) error {
	rec, err := records.FindByPk(app, fileoperations.Collection, id, false)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("file operation %s not found", id)
	}
	user, err := records.FindByPk(app, "users", rec.GetString("userId"), false)
	if err != nil {
		return err
	}
	if user == nil {
		return fmt.Errorf("user %s not found", rec.GetString("userId"))
	}
	actor := &policy.Actor{User: user}
	ops, err := policy.LoadFileOperations(app, actor, []*core.Record{rec})
	if err != nil {
		return err
	}
	op := ops[0]

	run := func() error {
		if err := e.update(app, op, user, map[string]any{"state": "creating"}); err != nil {
			return err
		}
		file, err := os.CreateTemp("", "export-*.zip")
		if err != nil {
			return err
		}
		defer os.Remove(file.Name())
		defer file.Close()

		if err := e.export(ctx, app, op.Record, user, format, file); err != nil {
			return err
		}
		if err := e.update(app, op, user, map[string]any{"state": "uploading"}); err != nil {
			return err
		}
		stat, err := file.Stat()
		if err != nil {
			return err
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return err
		}
		key := op.GetString("key")
		if err := e.deps.Storage.StoreReader(key, file, "application/zip"); err != nil {
			return err
		}
		return e.update(app, op, user, map[string]any{"size": stat.Size(), "state": "complete", "url": files.URLForKey(key)})
	}

	err = run()
	if err != nil {
		if uerr := e.update(app, op, user, map[string]any{"state": "error", "error": truncateWithEllipsis(err.Error(), 255)}); uerr != nil {
			err = errors.Join(err, uerr)
		}
	}
	e.notify(app, op.Record, user)
	return err
}

// update is ExportTask.updateFileOperation: it saves the changes without
// an audit event and publishes fileOperations.update with the operation as
// presented, without storing it, as Event.schedule does.
func (e *exporter) update(app core.App, op *policy.FileOperation, user *core.Record, changes map[string]any) error {
	for k, v := range changes {
		op.Set(k, v)
	}
	if err := app.Save(op.Record); err != nil {
		return err
	}
	return e.deps.Events.Publish(app, events.Event{
		Name:      "fileOperations.update",
		ModelID:   op.Id,
		TeamID:    op.GetString("teamId"),
		ActorID:   op.GetString("userId"),
		Data:      fileoperations.Present(op, user),
		CreatedAt: time.Now().UTC(),
	})
}

// notify is ExportTask.createNotification: an in-app notification of the
// finished export, for a user subscribed to them. A failure is logged and
// leaves the export as it is.
func (e *exporter) notify(app core.App, op, user *core.Record) {
	settings := map[string]any{}
	_ = user.UnmarshalJSONField("notificationSettings", &settings)
	if subscribed, ok := settings[exportCompleted].(bool); ok && !subscribed {
		return
	}
	err := func() error {
		n, err := records.NewIn(app, "notifications")
		if err != nil {
			return err
		}
		n.Load(map[string]any{
			"event":           exportCompleted,
			"userId":          user.Id,
			"actorId":         user.Id,
			"teamId":          user.GetString("teamId"),
			"fileOperationId": op.Id,
			// The source lets the notification be revoked if access is lost.
			"documentId":          op.GetString("documentId"),
			"outlineCollectionId": op.GetString("outlineCollectionId"),
		})
		if err := app.Save(n); err != nil {
			return err
		}
		return e.deps.Events.Publish(app, events.Event{
			Name:         "notifications.create",
			ModelID:      n.Id,
			UserID:       user.Id,
			TeamID:       n.GetString("teamId"),
			ActorID:      user.Id,
			DocumentID:   n.GetString("documentId"),
			CollectionID: n.GetString("outlineCollectionId"),
			CreatedAt:    time.Now().UTC(),
		})
	}()
	if err != nil {
		app.Logger().Error("Failed to create export notification", "fileOperationId", op.Id, "error", err)
	}
}

// export is ExportTask.loadDataAndExport: it writes the operation's
// document with its children, or its collections, to w as a zip.
func (e *exporter) export(ctx context.Context, app core.App, op, user *core.Record, format string, w io.Writer) error {
	t := &treeExport{
		ctx: ctx, app: app, deps: e.deps, format: format,
		includeAttachments: exportOption(op, "includeAttachments", true),
		paths:              newPathMap(),
	}

	if documentID := op.GetString("documentId"); documentID != "" {
		d, err := Find(app, documentID, false)
		if err != nil {
			return err
		}
		if d == nil {
			return fmt.Errorf("document %s not found", documentID)
		}
		var node *Node
		if c, err := records.FindByPk(app, "collections", d.GetString("outlineCollectionId"), false); err != nil {
			return err
		} else if c != nil {
			node = documentTree(c, d.Id)
		}
		if node == nil {
			return errors.New("Document not found in collection tree")
		}
		root := files.SerializeFilename(displayTitle(d))
		t.paths.set(urls.DocumentPath(d.GetString("title"), d.GetString("urlId")), root+"."+t.extension())
		t.addTree(node.Children, root)
		return t.write(w)
	}

	if op.GetString("outlineCollectionId") == "" && t.includeAttachments && e.maxSize > 0 {
		var total struct {
			Total int64 `db:"total"`
		}
		err := app.DB().NewQuery("SELECT COALESCE(SUM(size), 0) AS total FROM attachments WHERE teamId = {:team}").
			Bind(dbx.Params{"team": user.GetString("teamId")}).One(&total)
		if err != nil {
			return err
		}
		if total.Total > e.maxSize {
			return api.ValidationError("%s of attachments in workspace is larger than maximum export size of %s.",
				files.HumanBytes(total.Total), files.HumanBytes(e.maxSize))
		}
	}

	q := app.RecordQuery("collections").
		AndWhere(dbx.HashExp{"teamId": user.GetString("teamId"), "deletedAt": ""}).
		OrderBy("createdAt ASC")
	if !exportOption(op, "includePrivate", false) {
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

	used := map[string]bool{}
	for _, c := range collections {
		nodes := structureOf(c)
		if len(nodes) == 0 {
			continue
		}
		name := files.SerializeFilename(c.GetString("name"))
		root := name
		for i := 1; used[root]; i++ {
			root = name + " (" + strconv.Itoa(i) + ")"
		}
		used[root] = true
		t.addTree(nodes, root)
	}
	return t.write(w)
}

// exportOption is a boolean of the operation's options, or def when it is
// not set.
func exportOption(op *core.Record, name string, def bool) bool {
	opts := map[string]any{}
	_ = op.UnmarshalJSONField("options", &opts)
	if v, ok := opts[name].(bool); ok {
		return v
	}
	return def
}

// pathMap maps document urls to their path in the archive, in the order
// they were added, as ExportDocumentTreeTask's path map does.
type pathMap struct {
	urls  []string
	byURL map[string]string
	inUse map[string]bool
}

func newPathMap() *pathMap {
	return &pathMap{byURL: map[string]string{}, inUse: map[string]bool{}}
}

func (m *pathMap) set(url, p string) {
	if _, ok := m.byURL[url]; !ok {
		m.urls = append(m.urls, url)
	}
	m.byURL[url] = p
	m.inUse[p] = true
}

// treeExport is ExportDocumentTreeTask writing one archive.
type treeExport struct {
	ctx                context.Context
	app                core.App
	deps               service.Deps
	format             string
	includeAttachments bool
	paths              *pathMap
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
	ext := t.extension()
	for _, n := range nodes {
		title := files.SerializeFilename(n.Title)
		if title == "" {
			title = "Untitled"
		}
		p := path.Join(root, title+"."+ext)
		for i := 1; t.paths.inUse[p]; i++ {
			p = path.Join(root, title+" ("+strconv.Itoa(i)+")."+ext)
		}
		t.paths.set(n.URL, p)

		// Imported documents link to others as /doc/<id>.
		t.paths.set("/doc/"+n.ID, p)
		if len(n.Children) > 0 {
			t.addTree(n.Children, path.Join(root, title))
		}
	}
}

// write is ZipHelper.toTmpFile with addDocumentsToArchive: it adds each
// document of the path map once.
func (t *treeExport) write(w io.Writer) error {
	z := files.NewArchive(t.ctx, w, t.deps.Storage, t.app.Logger())
	done := map[string]bool{}
	for _, url := range t.paths.urls {
		p := t.paths.byURL[url]
		if done[p] {
			continue
		}
		done[p] = true
		if err := t.addDocument(z, strings.TrimPrefix(url, "/doc/"), p); err != nil {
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
	for _, a := range attachments {
		key := a.GetString("key")
		if key == "" || strings.HasSuffix(key, "/") {
			t.app.Logger().Warn("Skipping attachment with invalid key", "attachmentId", a.Id, "teamId", a.GetString("teamId"), "key", key)
			continue
		}
		redirect := files.RedirectURL(a.Id)

		// Small images referenced once are inlined in HTML.
		if t.format == "html" {
			if uri, size, ok := inlineImage(t.deps.Storage, text, a, inlined); ok {
				text = strings.ReplaceAll(text, redirect, uri)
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
		text = strings.ReplaceAll(text, redirect, urls.EncodeURI(ref))
	}

	for _, link := range internalLink.FindAllString(text, -1) {
		target, ok := t.paths.byURL[link]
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

// truncateWithEllipsis is lodash's truncate: s cut to n characters, the
// last three of them "...".
func truncateWithEllipsis(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-3]) + "..."
}
