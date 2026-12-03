package imports

// This file is ImportsProcessor (server/queues/processors/ImportsProcessor.ts):
// it starts an import's tasks, saves the collections and documents they
// read once all are done, and deletes them with the import.

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// colorPalette is colorPalette in shared/constants.ts.
var colorPalette = []string{
	"#4E5C6E", "#0366D6", "#2BC2FF", "#9E5CF7", "#FF825C", "#FF5C80",
	"#FFBE0B", "#42DED1", "#00D084", "#FF4DFA", "#2F362F",
}

// taskBatch is how many tasks are read at once: their output can be large.
const taskBatch = 5

// RootItem is an item of an import's input: a root node of the source
// (BaseImportInput, with the externalId every importer gives it).
type RootItem struct {
	ExternalID string `json:"externalId"`
	Permission string `json:"permission,omitempty"`

	// Synthetic marks a root node that only groups loose pages, which is
	// left out when importing into an existing collection or document.
	Synthetic bool `json:"synthetic,omitempty"`
}

// rootItems decodes the import's input.
func rootItems(imp *core.Record) ([]RootItem, error) {
	var items []RootItem
	if raw := records.JSON(imp, "input"); len(raw) > 0 {
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// process is ImportsProcessor.perform.
func (r *runner) process(ctx context.Context, app core.App, ev events.Event) error {
	var (
		source *core.Record
		err    error
	)
	switch ev.Name {
	case "imports.create":
		err = r.onCreation(ctx, app, ev.ModelID)
	case "imports.processed":
		source, err = r.onProcessed(ctx, app, ev.ModelID)
	case "imports.delete":
		err = r.onDeletion(ctx, app, ev)
	}
	if err != nil {
		if ev.Name != "imports.delete" {
			if imp, findErr := records.FindByPk(app, Collection, ev.ModelID, true); findErr == nil && imp != nil {
				imp.Set("error", truncateWithEllipsis(err.Error(), maxErrorLength))
				if saveErr := app.Save(imp); saveErr != nil {
					app.Logger().Error("Failed to save an import's error", "importId", imp.Id, "error", saveErr)
				}
			}
		}
		return err
	}
	if source != nil {
		if err := app.Delete(source); err != nil {
			app.Logger().Warn("Failed to delete source attachment after import", "attachmentId", source.Id, "importId", ev.ModelID, "teamId", ev.TeamID, "message", err.Error())
		}
	}
	return nil
}

// processorFailed is ImportsProcessor.onFailed: the import is errored,
// unless it has ended already.
func (r *runner) processorFailed(app core.App, ev events.Event) error {
	return app.RunInTransaction(func(tx core.App) error {
		imp, err := records.FindByPk(tx, Collection, ev.ModelID, false)

		// A cancel, or an import that ended, keeps its outcome.
		if err != nil || imp == nil || slices.Contains(policy.ImportTerminalStates, imp.GetString("state")) {
			return err
		}
		imp.Set("state", policy.ImportErrored)
		return tx.SaveWithContext(audited(imp, reqctx.EventOptions{}), imp)
	})
}

// loadActive loads the import for the processor, or nil when it is not
// the importer's, or has failed or been canceled.
func (r *runner) loadActive(app core.App, id string) (*core.Record, error) {
	imp, err := records.FindByPk(app, Collection, id, true)
	if err != nil || imp == nil {
		return nil, err
	}
	state := imp.GetString("state")
	if imp.GetString("service") != r.im.Service || state == policy.ImportErrored || state == policy.ImportCanceled {
		return nil, nil
	}
	return imp, nil
}

// onCreation handles imports.create: the import's first tasks are created
// and the first is scheduled. An import with nothing to import fails. The
// importer reads its source before the transaction, which would otherwise
// hold SQLite's only writer while it waits.
func (r *runner) onCreation(ctx context.Context, app core.App, id string) error {
	imp, err := r.loadActive(app, id)

	// A job that runs again once its import started creates no tasks.
	if err != nil || imp == nil || imp.GetString("state") != policy.ImportCreated {
		return err
	}
	roots, err := rootItems(imp)
	if err != nil {
		return err
	}
	var items []json.RawMessage
	if len(roots) > 0 {
		run := &Run{App: app, Deps: r.deps, Files: r.files, Import: imp}
		if items, err = r.im.TasksInput(ctx, run); err != nil {
			return err
		}
	}
	return app.RunInTransaction(func(tx core.App) error {
		// The import is read again, as it may have been canceled meanwhile.
		current, err := r.loadActive(tx, id)
		if err != nil || current == nil || current.GetString("state") != policy.ImportCreated {
			return err
		}
		current.Set("input", imp.Get("input"))
		if len(items) == 0 {
			current.Set("state", policy.ImportErrored)
			current.Set("error", "Nothing to import")
			return tx.SaveWithContext(audited(current, reqctx.EventOptions{}), current)
		}
		phase := phasePage
		if r.im.ProcessBootstrap != nil {
			phase = phaseBootstrap
		}
		tasks, err := createTasks(tx, current.Id, phase, items)
		if err != nil {
			return err
		}
		current.Set("state", policy.ImportInProgress)
		if err := tx.Save(current); err != nil {
			return err
		}
		return r.schedule(tx, tasks[0].Id)
	})
}

// destination is ImportDestination: the existing collection, and document
// within it, that the import's root nodes go into, as documents.
type destination struct {
	collection *core.Record
	document   *core.Record
}

// documentID is the destination document's id, or "" at the collection's
// root.
func (d *destination) documentID() string {
	if d.document == nil {
		return ""
	}
	return d.document.Id
}

// resolveDestination is resolveDestination: the import's destination, as
// it is now, or nil when it has none.
func resolveDestination(app core.App, imp *core.Record) (*destination, error) {
	if id := imp.GetString("documentId"); id != "" {
		d, err := documents.Find(app, id, false)
		if err != nil {
			return nil, err
		}
		var c *core.Record
		if d != nil && d.GetString("archivedAt") == "" && d.GetString("outlineCollectionId") != "" {
			if c, err = collections.Find(app, d.GetString("outlineCollectionId"), false); err != nil {
				return nil, err
			}
		}
		if c == nil {
			return nil, fmt.Errorf("Import destination document %s is no longer available", id)
		}
		return &destination{collection: c, document: d}, nil
	}
	if id := imp.GetString("outlineCollectionId"); id != "" {
		c, err := collections.Find(app, id, false)
		if err != nil {
			return nil, err
		}
		if c == nil {
			return nil, fmt.Errorf("Import destination collection %s is no longer available", id)
		}
		return &destination{collection: c}, nil
	}
	return nil, nil
}

// onProcessed handles imports.processed: the collections and documents the
// tasks read are saved, and the import completes. It returns the uploaded
// file of the import, to delete once it has completed.
//
// The saved records are worked out first, outside a transaction, since that
// converts every document to markdown, and SQLite has one writer: a long
// transaction would hold up every other change.
func (r *runner) onProcessed(ctx context.Context, app core.App, id string) (*core.Record, error) {
	imp, err := r.loadActive(app, id)

	// A job that runs again once its import completed saves nothing twice.
	if err != nil || imp == nil || imp.GetString("state") != policy.ImportProcessed {
		return nil, err
	}
	p, err := r.plan(ctx, app, imp)
	if err != nil {
		return nil, err
	}
	var source *core.Record
	err = app.RunInTransaction(func(tx core.App) error {
		imp, err := r.loadActive(tx, id)
		if err != nil || imp == nil || imp.GetString("state") != policy.ImportProcessed {
			return err
		}
		if err := p.save(tx, imp); err != nil {
			return err
		}
		storageKey, _ := scratchOf(imp)["storageKey"].(string)
		imp.Set("state", policy.ImportCompleted)
		imp.Set("scratch", nil)
		imp.Set("error", "")
		if err := tx.SaveWithContext(audited(imp, reqctx.EventOptions{}), imp); err != nil {
			return err
		}
		if storageKey == "" {
			return nil
		}
		source, err = tx.FindFirstRecordByFilter("attachments", "key = {:key} && teamId = {:team}",
			dbx.Params{"key": storageKey, "team": imp.GetString("teamId")})
		if errors.Is(err, sql.ErrNoRows) {
			source, err = nil, nil
		}
		return err
	})
	return source, err
}

// scratchOf decodes the import's scratch, which is empty once it completed.
func scratchOf(imp *core.Record) map[string]any {
	var scratch map[string]any
	_ = json.Unmarshal(records.JSON(imp, "scratch"), &scratch)
	return scratch
}

// plan is the records an import saves (createCollectionsAndDocuments),
// worked out before they are saved.
type plan struct {
	imp  *core.Record
	dest *destination
	rows []*row
}

// row is a collection or document an import saves.
type row struct {
	collection bool
	externalID string
	id         string
	fields     map[string]any
	createdAt  types.DateTime
	updatedAt  types.DateTime
}

// urlIDTarget is what an exported urlId is saved as: a collection or a
// document with a new urlId.
type urlIDTarget struct {
	urlID, title string
	collection   bool
}

// planner works out an import's plan.
type planner struct {
	app    core.App
	conv   content.Converter
	imp    *core.Record
	dest   *destination
	roots  map[string]RootItem
	idMap  map[string]string
	urlIDs map[string]urlIDTarget
	users  map[string]string

	// mentioned caches the documents that earlier imports saved, by
	// external id.
	mentioned map[string]string
	now       types.DateTime
	colIndex  string
}

func (r *runner) plan(ctx context.Context, app core.App, imp *core.Record) (*plan, error) {
	dest, err := resolveDestination(app, imp)
	if err != nil {
		return nil, err
	}
	roots, err := rootItems(imp)
	if err != nil {
		return nil, err
	}
	pl := &planner{
		app: app, conv: r.deps.Content, imp: imp, dest: dest,
		roots: map[string]RootItem{}, idMap: map[string]string{}, urlIDs: map[string]urlIDTarget{},
		users: map[string]string{}, mentioned: map[string]string{}, now: types.NowDateTime(),
	}
	for _, root := range roots {
		if _, ok := pl.roots[root.ExternalID]; !ok {
			pl.roots[root.ExternalID] = root
		}
	}
	if dest == nil {
		if pl.colIndex, err = collections.FirstIndex(app, imp.GetString("createdById")); err != nil {
			return nil, err
		}
	}

	// Pre-pass: each exported urlId gets the urlId it is saved with, so
	// that links to it can be rewritten as the documents are worked out.
	err = eachTask(app, imp.Id, func(_ []TaskItem, outputs []Output) error {
		for _, out := range outputs {
			if out.URLID == "" {
				continue
			}
			if _, ok := pl.urlIDs[out.URLID]; ok {
				continue
			}
			_, isRoot := pl.roots[out.ExternalID]
			target := urlIDTarget{title: out.Title, collection: dest == nil && isRoot}
			table := "documents"
			if target.collection {
				table = "collections"
			}
			if target.urlID, err = preserveURLID(app, table, out.URLID); err != nil {
				return err
			}
			pl.urlIDs[out.URLID] = target
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	p := &plan{imp: imp, dest: dest}
	teamID := imp.GetString("teamId")

	// The synthetic root nodes left out in a destination, whose pages go
	// right into the destination document (or the collection's root, "").
	rootParent := map[string]string{}

	err = eachTask(app, imp.Id, func(items []TaskItem, outputs []Output) error {
		byID := map[string]Output{}
		for _, out := range outputs {
			byID[out.ExternalID] = out
		}
		for _, item := range items {
			internalID := pl.internalID(item.ExternalID)
			out, ok := byID[item.ExternalID]

			// Items without output failed to be read.
			if !ok {
				continue
			}
			root, isRoot := pl.roots[item.ExternalID]
			if isRoot && dest != nil && root.Synthetic {
				rootParent[item.ExternalID] = dest.documentID()
				continue
			}
			data, err := pl.rewriteReferences(out.Content)
			if err != nil {
				return err
			}
			markdown := ""
			if !content.IsEmpty(data) {
				if markdown, err = pl.conv.ProsemirrorToMarkdown(ctx, data, content.MarkdownOptions{}); err != nil {
					return err
				}
			}
			createdBy, err := pl.author(out)
			if err != nil {
				return err
			}
			rw := &row{externalID: item.ExternalID, id: internalID, createdAt: pl.dateOr(out.CreatedAt), updatedAt: pl.dateOr(out.UpdatedAt)}
			urlID := pl.urlIDs[out.URLID].urlID
			sourceMetadata := map[string]any{"externalId": item.ExternalID, "externalName": out.Title, "createdByName": present.Nullable(out.Author)}

			if isRoot && dest == nil {
				// Imported collections go first in the sidebar.
				if pl.colIndex, err = fractional.Between("", pl.colIndex); err != nil {
					return err
				}
				icon, color := out.Icon, out.Color
				if icon == "" {
					icon = "collection"
					if color == "" {
						color = colorPalette[rand.IntN(len(colorPalette))]
					}
				}
				rw.collection = true
				rw.fields = map[string]any{
					"urlId":          cmp.Or(urlID, urls.NewURLID()),
					"name":           out.Title,
					"icon":           icon,
					"color":          color,
					"content":        data,
					"description":    truncateWithEllipsis(markdown, collections.MaxDescriptionLength),
					"createdById":    createdBy,
					"teamId":         teamID,
					"apiImportId":    imp.Id,
					"index":          pl.colIndex,
					"sort":           map[string]any{"field": "index", "direction": "asc"},
					"permission":     root.Permission,
					"sourceMetadata": sourceMetadata,
				}
				p.rows = append(p.rows, rw)
				continue
			}

			collectionID, parentID := pl.placement(item, isRoot, rootParent)
			rw.fields = map[string]any{
				"publishedAt":         pl.dateOr(cmp.Or(out.PublishedAt, out.UpdatedAt, out.CreatedAt)),
				"title":               out.Title,
				"urlId":               urlID,
				"icon":                out.Icon,
				"color":               out.Color,
				"content":             data,
				"text":                markdown,
				"outlineCollectionId": collectionID,
				"parentDocumentId":    parentID,
				"createdById":         createdBy,
				"lastModifiedById":    createdBy,
				"teamId":              teamID,
				"apiImportId":         imp.Id,
				"sourceMetadata":      sourceMetadata,
			}
			p.rows = append(p.rows, rw)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// placement is the collection and parent document of a document: in a
// destination, the destination's collection, with root nodes and their
// pages under the destination; otherwise its root node's collection, under
// its parent.
func (pl *planner) placement(item TaskItem, isRoot bool, rootParent map[string]string) (collectionID, parentID string) {
	_, parentIsRoot := pl.roots[item.ParentExternalID]
	isRootDocument := item.ParentExternalID == "" || parentIsRoot
	var parentInternal string
	if item.ParentExternalID != "" {
		parentInternal = pl.internalID(item.ParentExternalID)
	}
	if pl.dest == nil {
		if root := item.root(); root != "" {
			collectionID = pl.internalID(root)
		}
		if !isRootDocument {
			parentID = parentInternal
		}
		return collectionID, parentID
	}
	collectionID = pl.dest.collection.Id
	switch {
	case isRoot:
		parentID = pl.dest.documentID()
	case isRootDocument:
		root := cmp.Or(item.ParentExternalID, item.root())
		if override, ok := rootParent[root]; ok {
			parentID = override
		} else if root != "" {
			parentID = pl.internalID(root)
		} else {
			parentID = pl.dest.documentID()
		}
	default:
		parentID = parentInternal
	}
	return collectionID, parentID
}

// internalID is getInternalId without a team: the id the record of an
// external id is saved with.
func (pl *planner) internalID(externalID string) string {
	if id, ok := pl.idMap[externalID]; ok {
		return id
	}
	id := uuid.NewString()
	pl.idMap[externalID] = id
	return id
}

// mentionedID is getInternalId with the team: a mentioned page that an
// earlier import saved keeps its document.
func (pl *planner) mentionedID(externalID string) (string, error) {
	if id, ok := pl.idMap[externalID]; ok {
		return id, nil
	}
	if id, ok := pl.mentioned[externalID]; ok {
		return id, nil
	}
	var existing string
	err := pl.app.DB().Select("id").From("documents").
		Where(dbx.HashExp{"teamId": pl.imp.GetString("teamId"), "deletedAt": ""}).
		AndWhere(dbx.NewExp("json_extract([[sourceMetadata]], '$.externalId') = {:externalId}", dbx.Params{"externalId": externalID})).
		Limit(1).Row(&existing)
	if err == nil {
		pl.mentioned[externalID] = existing
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return pl.internalID(externalID), nil
}

// author is resolveExternalUserId: the user of the team who wrote the
// page in the source, matched by id and then by email, or the importing
// user.
func (pl *planner) author(out Output) (string, error) {
	teamID := pl.imp.GetString("teamId")
	find := func(key string, where dbx.Expression) (string, bool, error) {
		if id, ok := pl.users[key]; ok {
			return id, id != "", nil
		}
		var id string
		err := pl.app.DB().Select("id").From("users").Where(where).AndWhere(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).Limit(1).Row(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", false, err
		}
		pl.users[key] = id
		return id, id != "", nil
	}
	if out.CreatedByID != "" {
		if id, ok, err := find("id:"+out.CreatedByID, dbx.HashExp{"id": out.CreatedByID}); err != nil || ok {
			return id, err
		}
	}
	if out.CreatedByEmail != "" {
		// Emails are stored as the provider gave them, so they are compared
		// ignoring case.
		email := strings.ToLower(strings.TrimSpace(out.CreatedByEmail))
		id, ok, err := find("email:"+email, dbx.NewExp("LOWER([[email]]) = {:email}", dbx.Params{"email": email}))
		if err != nil || ok {
			if ok && out.CreatedByID != "" {
				pl.users["id:"+out.CreatedByID] = id
			}
			return id, err
		}
	}
	return pl.imp.GetString("createdById"), nil
}

// dateOr is t, or the time the import is saved.
func (pl *planner) dateOr(t *time.Time) types.DateTime {
	if t == nil {
		return pl.now
	}
	d, err := types.ParseDateTime(*t)
	if err != nil {
		return pl.now
	}
	return d
}

// internalLink is a link to a document or collection of the server: its
// slug and urlId, and the rest of the link.
var internalLink = regexp.MustCompile(`^/(?:doc|collection)/([^/?#]+)(.*)$`)

// rewriteReferences is rewriteReferences: mentions point at the imported
// documents and collections, attachments get their size, and links to
// exported documents and collections point at their new paths.
func (pl *planner) rewriteReferences(data content.Data) (content.Data, error) {
	if content.IsEmpty(data) {
		return data, nil
	}
	var attachmentIDs []string
	_, _ = content.Apply(data, func(n map[string]any) {
		if n["type"] == "attachment" {
			if attrs, ok := n["attrs"].(map[string]any); ok {
				if id, ok := attrs["id"].(string); ok {
					attachmentIDs = append(attachmentIDs, id)
				}
			}
		}
	})
	attachments, err := files.FindAttachments(pl.app, pl.imp.GetString("teamId"), attachmentIDs)
	if err != nil {
		return nil, err
	}
	sizes := map[string]int{}
	for _, a := range attachments {
		sizes[a.Id] = a.GetInt("size")
	}
	var failed error
	out, err := content.Apply(data, func(n map[string]any) {
		attrs, _ := n["attrs"].(map[string]any)
		switch n["type"] {
		case "mention":
			if attrs == nil {
				attrs = map[string]any{}
				n["attrs"] = attrs
			}
			externalID, _ := attrs["modelId"].(string)
			modelID, err := pl.mentionedID(externalID)
			if err != nil {
				failed = err
				return
			}
			_, isRoot := pl.roots[externalID]
			mentionType := "document"
			if pl.dest == nil && isRoot {
				mentionType = "collection"
			}
			attrs["id"] = uuid.NewString()
			attrs["actorId"] = pl.imp.GetString("createdById")
			attrs["modelId"] = modelID
			attrs["type"] = mentionType
		case "attachment":
			if attrs != nil {
				// An unknown attachment gets the node's default size, 0.
				id, _ := attrs["id"].(string)
				attrs["size"] = sizes[id]
			}
		default:
			pl.rewriteLinks(n)
		}
	})
	if failed != nil {
		return nil, failed
	}
	return out, err
}

// rewriteLinks points the node's links to exported documents and
// collections at their new paths, as documents or collections as they are
// saved.
func (pl *planner) rewriteLinks(n map[string]any) {
	marks, _ := n["marks"].([]any)
	for _, m := range marks {
		mark, _ := m.(map[string]any)
		if mark["type"] != "link" {
			continue
		}
		attrs, _ := mark["attrs"].(map[string]any)
		href, _ := attrs["href"].(string)
		match := internalLink.FindStringSubmatch(href)
		if match == nil {
			continue
		}
		_, urlID := urls.ParseID(match[1])
		target, ok := pl.urlIDs[urlID]
		if urlID == "" || !ok {
			continue
		}
		path := urls.DocumentPath(target.title, target.urlID)
		if target.collection {
			path = urls.CollectionPath(target.title, target.urlID)
		}
		attrs["href"] = path + match[2]
	}
}

// eachTask calls fn with the input and output of the import's tasks, in
// the order they were created, a few tasks at a time.
func eachTask(app core.App, importID string, fn func(items []TaskItem, outputs []Output) error) error {
	var ids []string
	err := app.DB().Select("id").From(TasksCollection).Where(dbx.HashExp{"importId": importID}).
		OrderBy("createdAt ASC", "id ASC").Column(&ids)
	if err != nil {
		return err
	}
	for batch := range slices.Chunk(ids, taskBatch) {
		tasks, err := app.FindRecordsByIds(TasksCollection, batch)
		if err != nil {
			return err
		}
		byID := map[string]*core.Record{}
		for _, task := range tasks {
			byID[task.Id] = task
		}
		for _, id := range batch {
			task := byID[id]
			if task == nil {
				continue
			}
			var items []TaskItem
			var outputs []Output
			if err := json.Unmarshal(records.JSON(task, "input"), &items); err != nil {
				return err
			}
			if raw := records.JSON(task, "output"); raw != nil {
				if err := json.Unmarshal(raw, &outputs); err != nil {
					return err
				}
			}
			if err := fn(items, outputs); err != nil {
				return err
			}
		}
	}
	return nil
}

// preserveURLID keeps an exported urlId that no collection or document
// (deleted ones too) has, or makes a new one.
func preserveURLID(app core.App, table, urlID string) (string, error) {
	n, err := app.CountRecords(table, dbx.HashExp{"urlId": urlID})
	if err != nil {
		return "", err
	}
	if n > 0 {
		return urls.NewURLID(), nil
	}
	return urlID, nil
}

// save writes the plan, in the import's transaction: the collections and
// documents, then the collections' structures. Documents are created
// published, but join a structure only once every document exists, so
// that each brings its subtree.
func (p *plan) save(tx core.App, imp *core.Record) error {
	dest, err := resolveDestination(tx, imp)
	if err != nil {
		return err
	}
	if !sameDestination(dest, p.dest) {
		return errors.New("the import's destination changed while the import was saved")
	}
	var created []*core.Record
	for _, rw := range p.rows {
		if rw.collection {
			c, err := p.saveCollection(tx, rw)
			if err != nil {
				return err
			}
			created = append(created, c)
		} else if err := p.saveDocument(tx, rw); err != nil {
			return err
		}
	}
	if dest != nil {
		return p.addToDestination(tx, dest)
	}
	for _, c := range created {
		var roots []*core.Record
		err := tx.RecordQuery("documents").
			Where(dbx.HashExp{"outlineCollectionId": c.Id, "parentDocumentId": "", "deletedAt": ""}).
			OrderBy("createdAt DESC", "id ASC").All(&roots)
		if err != nil {
			return err
		}
		if err := documents.AppendToStructure(tx, c, roots); err != nil {
			return err
		}

		// Written without an event: the collection's creation was announced,
		// and Node saves the structure silently too.
		structure, err := json.Marshal(c.Get("documentStructure"))
		if err != nil {
			return err
		}
		if _, err := tx.DB().Update("collections", dbx.Params{"documentStructure": string(structure)}, dbx.HashExp{"id": c.Id}).Execute(); err != nil {
			return err
		}
	}
	return nil
}

// sameDestination reports whether the destination is the one planned for.
func sameDestination(a, b *destination) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.collection.Id == b.collection.Id && a.documentID() == b.documentID()
}

// newRow is the row's record in the table, with its id and dates.
func newRow(tx core.App, table string, rw *row) (*core.Record, error) {
	rec, err := records.NewIn(tx, table)
	if err != nil {
		return nil, err
	}
	rec.Id = rw.id
	rec.Load(rw.fields)
	rec.SetRaw("createdAt", rw.createdAt)
	rec.SetRaw("updatedAt", rw.updatedAt)
	return rec, nil
}

// moveAttachments moves the attachments of the page with the external id
// to the document with the id, or out of any document for "".
func (p *plan) moveAttachments(tx core.App, externalID, documentID string) error {
	_, err := tx.DB().Update("attachments", dbx.Params{"documentId": documentID},
		dbx.HashExp{"documentId": externalID, "teamId": p.imp.GetString("teamId")}).Execute()
	return err
}

// saveCollection saves a root node as a collection, which its creator
// manages, and moves the attachments of its overview out of any document.
func (p *plan) saveCollection(tx core.App, rw *row) (*core.Record, error) {
	c, err := newRow(tx, "collections", rw)
	if err != nil {
		return nil, err
	}
	ctx := audited(p.imp, reqctx.EventOptions{Name: "create"})
	if err := tx.SaveWithContext(ctx, c); err != nil {
		return nil, err
	}
	if err := collections.EnsureManager(ctx, tx, c.Id, c.GetString("createdById")); err != nil {
		return nil, err
	}
	return c, p.moveAttachments(tx, rw.externalID, "")
}

// saveDocument saves a page as a document, and moves the page's
// attachments to it. In a destination, the document gets the memberships
// of its parent.
func (p *plan) saveDocument(tx core.App, rw *row) error {
	d, err := newRow(tx, "documents", rw)
	if err != nil {
		return err
	}
	ctx := audited(p.imp, reqctx.EventOptions{Name: "create", Data: map[string]any{"title": rw.fields["title"], "source": "import"}})
	if err := tx.SaveWithContext(documents.KeepStructure(ctx), d); err != nil {
		return err
	}
	if parentID := d.GetString("parentDocumentId"); p.dest != nil && parentID != "" {
		if err := documents.CopyMemberships(ctx, tx, parentID, d.Id); err != nil {
			return err
		}
	}
	return p.moveAttachments(tx, rw.externalID, d.Id)
}

// addToDestination appends the import's top documents, with their
// subtrees, to the destination's structure, and announces the change, as
// the collection existed before.
func (p *plan) addToDestination(tx core.App, dest *destination) error {
	var docs []*core.Record
	err := tx.RecordQuery("documents").
		Where(dbx.HashExp{"apiImportId": p.imp.Id, "outlineCollectionId": dest.collection.Id, "parentDocumentId": dest.documentID(), "deletedAt": ""}).
		OrderBy("createdAt ASC", "id ASC").All(&docs)
	if err != nil {
		return err
	}
	if err := documents.AppendToStructure(tx, dest.collection, docs); err != nil {
		return err
	}
	return tx.SaveWithContext(audited(p.imp, reqctx.EventOptions{Name: "update"}), dest.collection)
}

// onDeletion handles imports.delete: the collections and documents of a
// completed import are deleted. Documents added below imported ones since
// move up to the nearest document that was not imported.
func (r *runner) onDeletion(ctx context.Context, app core.App, ev events.Event) error {
	return app.RunInTransaction(func(tx core.App) error {
		imp, err := r.loadActive(tx, ev.ModelID)
		if err != nil || imp == nil || imp.GetString("state") != policy.ImportCompleted {
			return err
		}
		user, err := records.FindByPk(tx, "users", ev.ActorID, true)
		if err != nil {
			return err
		}
		if user == nil {
			return fmt.Errorf("user %s not found", ev.ActorID)
		}
		team, err := tx.FindRecordById("teams", user.GetString("teamId"))
		if err != nil {
			return err
		}
		req := service.NewTaskRequest(ctx, tx, r.deps, user, team, ev.IP)
		scope := dbx.HashExp{"teamId": imp.GetString("teamId"), "apiImportId": imp.Id, "deletedAt": ""}

		var created []*core.Record
		if err := tx.RecordQuery("collections").Where(scope).All(&created); err != nil {
			return err
		}
		for _, c := range created {
			if err := collections.Destroy(req, tx, c); err != nil {
				return err
			}
		}

		var imported []*core.Record
		if err := tx.RecordQuery("documents").Where(scope).All(&imported); err != nil {
			return err
		}
		if len(imported) == 0 {
			return nil
		}
		byID := map[string]*core.Record{}
		ids := make([]string, 0, len(imported))
		for _, d := range imported {
			byID[d.Id] = d
			ids = append(ids, d.Id)
		}

		var children []*core.Record
		err = tx.RecordQuery("documents").
			Where(dbx.In("parentDocumentId", list.ToInterfaceSlice(ids)...)).
			AndWhere(dbx.HashExp{"deletedAt": ""}).
			AndWhere(dbx.Not(dbx.HashExp{"apiImportId": imp.Id})).All(&children)
		if err != nil {
			return err
		}
		for _, d := range children {
			parentID := d.GetString("parentDocumentId")
			for byID[parentID] != nil {
				parentID = byID[parentID].GetString("parentDocumentId")
			}
			c, err := records.FindByPk(tx, "collections", d.GetString("outlineCollectionId"), false)
			if err != nil {
				return err
			}
			if c == nil {
				continue
			}
			if err := documents.Move(req, tx, d, c, parentID); err != nil {
				return err
			}
		}

		// Top documents go first, as deleting them deletes their subtrees,
		// then the rest, such as archived documents, which deleting does not
		// cascade to.
		var top, rest []string
		for _, d := range imported {
			if byID[d.GetString("parentDocumentId")] == nil {
				top = append(top, d.Id)
			} else {
				rest = append(rest, d.Id)
			}
		}
		for _, id := range slices.Concat(top, rest) {
			d, err := documents.Find(tx, id, false)
			if err != nil {
				return err
			}
			if d == nil {
				continue
			}
			if err := documents.Destroy(req, tx, d); err != nil {
				return err
			}
		}
		return nil
	})
}
