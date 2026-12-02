package relationships

import (
	"context"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Backlinks is BacklinksProcessor: a published document's links and
// mentions of other documents of its team are stored as backlink
// relationships, kept in step with its edits, and removed with it.
type Backlinks struct {
	Content content.Converter
}

// RegisterTasks registers BacklinksProcessor on the queue.
func RegisterTasks(q *jobs.Queue, conv content.Converter) {
	b := Backlinks{Content: conv}
	q.Processor("BacklinksProcessor", []string{"documents.publish", "documents.update", "documents.delete"}, b.Perform)
}

// Perform handles one event.
func (b Backlinks) Perform(ctx context.Context, app core.App, ev events.Event) error {
	backlinks := dbx.HashExp{"type": "backlink"}
	switch ev.Name {
	case "documents.publish", "documents.update":
		// Document.findByPk: drafts too, but not templates or deleted
		// documents.
		d, err := records.FindByPk(app, "documents", ev.DocumentID, false)
		if err != nil || d == nil || d.GetBool("template") {
			return err
		}
		// Backlinks are only created for published documents.
		if ev.Name == "documents.update" && d.GetString("publishedAt") == "" {
			return nil
		}
		linked, err := b.create(ctx, app, d)
		if err != nil || ev.Name == "documents.publish" {
			return err
		}
		// Backlinks that no longer exist go.
		where := dbx.And(backlinks, dbx.HashExp{"reverseDocumentId": ev.DocumentID}, dbx.NotIn("documentId", list.ToInterfaceSlice(linked)...))
		_, err = app.DB().Delete("relationships", where).Execute()
		return err

	case "documents.delete":
		where := dbx.And(backlinks, dbx.Or(dbx.HashExp{"reverseDocumentId": ev.DocumentID}, dbx.HashExp{"documentId": ev.DocumentID}))
		_, err := app.DB().Delete("relationships", where).Execute()
		return err
	}
	return nil
}

// create is createBacklinks: a backlink from every document of the team
// that d references, by id or by slug, that has none yet. It returns the
// ids of the referenced documents.
func (b Backlinks) create(ctx context.Context, app core.App, d *core.Record) ([]string, error) {
	data, err := content.DocumentData(ctx, b.Content, records.JSON(d, "content"), d.GetString("state"), d.GetString("text"))
	if err != nil {
		return nil, err
	}
	var ids, urlIDs []any
	for _, ref := range content.DocumentIDs(data) {
		if id, ok := urls.CanonicalUUID(ref); ok {
			ids = append(ids, id)
		} else if _, urlID := urls.ParseID(ref); urlID != "" {
			urlIDs = append(urlIDs, urlID)
		}
	}
	if len(ids) == 0 && len(urlIDs) == 0 {
		return nil, nil
	}

	var linked []string
	err = app.DB().Select("id").From("documents").Where(dbx.And(
		dbx.HashExp{"teamId": d.GetString("teamId"), "template": false, "deletedAt": ""},
		dbx.Not(dbx.HashExp{"id": d.Id}),
		dbx.Or(dbx.In("id", ids...), dbx.In("urlId", urlIDs...)),
	)).Column(&linked)
	if err != nil || len(linked) == 0 {
		return nil, err
	}

	var existing []string
	err = app.DB().Select("documentId").From("relationships").Where(dbx.And(
		dbx.HashExp{"reverseDocumentId": d.Id, "type": "backlink"},
		dbx.In("documentId", list.ToInterfaceSlice(linked)...),
	)).Column(&existing)
	if err != nil {
		return nil, err
	}
	collection, err := app.FindCollectionByNameOrId("relationships")
	if err != nil {
		return nil, err
	}
	for _, id := range linked {
		if list.ExistInSlice(id, existing) {
			continue
		}
		rel := core.NewRecord(collection)
		rel.Load(map[string]any{
			"documentId": id, "reverseDocumentId": d.Id,
			"userId": d.GetString("lastModifiedById"), "type": "backlink",
		})
		if err := app.Save(rel); err != nil {
			return nil, err
		}
	}
	return linked, nil
}
