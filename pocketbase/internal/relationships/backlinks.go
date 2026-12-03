package relationships

import (
	"context"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Backlinks is BacklinksProcessor: a published document's links and
// mentions of other documents of its team are stored as backlink
// relationships, kept in step with its edits, and removed with it.
type Backlinks struct {
	Content content.Converter
}

// BacklinksProcessor is the name of the processor's jobs. Their payload is
// the event.
const BacklinksProcessor = "BacklinksProcessor"

// RegisterTasks registers BacklinksProcessor on the queue.
func RegisterTasks(q *jobs.Queue, deps service.Deps) {
	b := Backlinks{Content: deps.Content}
	q.Processor(BacklinksProcessor, []string{"documents.publish", "documents.update", "documents.delete"}, b.Perform)
}

// Perform handles one event.
func (b Backlinks) Perform(ctx context.Context, app core.App, ev events.Event) error {
	backlinks := dbx.HashExp{"type": "backlink"}
	switch ev.Name {
	case "documents.publish", "documents.update":
		// The document is read in the transaction, so that concurrent jobs
		// of successive edits, or of an edit and a delete, apply in commit
		// order and the last one wins.
		return app.RunInTransaction(func(tx core.App) error {
			// Document.findByPk: drafts too, but not templates or deleted
			// documents.
			d, err := records.FindByPk(tx, "documents", ev.DocumentID, false)
			if err != nil || d == nil || d.GetBool("template") {
				return err
			}

			// Backlinks are only created for published documents.
			if ev.Name == "documents.update" && d.GetString("publishedAt") == "" {
				return nil
			}
			data, err := content.DocumentData(ctx, b.Content, records.JSON(d, "content"), d.GetString("state"), d.GetString("text"))
			if err != nil {
				return err
			}
			refs, err := content.DocumentIDs(data)
			if err != nil {
				return err
			}
			linked, err := createBacklinks(tx, d, refs)
			if err != nil || ev.Name == "documents.publish" {
				return err
			}

			// Backlinks that no longer exist go.
			where := dbx.And(backlinks, dbx.HashExp{"reverseDocumentId": d.Id}, dbx.NotIn("documentId", list.ToInterfaceSlice(linked)...))
			_, err = tx.DB().Delete(collection, where).Execute()
			return err
		})

	case "documents.delete":
		where := dbx.And(backlinks, dbx.Or(dbx.HashExp{"reverseDocumentId": ev.DocumentID}, dbx.HashExp{"documentId": ev.DocumentID}))
		_, err := app.DB().Delete(collection, where).Execute()
		return err
	}
	return nil
}

// createBacklinks adds a backlink from every document of the team that d
// references (refs, ids or slugs) and has none yet. It returns the ids of
// the referenced documents.
func createBacklinks(tx core.App, d *core.Record, refs []string) ([]string, error) {
	var ids, urlIDs []any
	for _, ref := range refs {
		if id, urlID := urls.ParseID(ref); id != "" {
			ids = append(ids, id)
		} else if urlID != "" {
			urlIDs = append(urlIDs, urlID)
		}
	}
	if len(ids) == 0 && len(urlIDs) == 0 {
		return nil, nil
	}

	var linked []string
	err := tx.DB().Select("id").From("documents").Where(dbx.And(
		dbx.HashExp{"teamId": d.GetString("teamId"), "template": false, "deletedAt": ""},
		dbx.Not(dbx.HashExp{"id": d.Id}),
		dbx.Or(dbx.In("id", ids...), dbx.In("urlId", urlIDs...)),
	)).Column(&linked)
	if err != nil || len(linked) == 0 {
		return nil, err
	}

	var existing []string
	err = tx.DB().Select("documentId").From(collection).Where(dbx.And(
		dbx.HashExp{"reverseDocumentId": d.Id, "type": "backlink"},
		dbx.In("documentId", list.ToInterfaceSlice(linked)...),
	)).Column(&existing)
	if err != nil {
		return nil, err
	}
	for _, id := range linked {
		if slices.Contains(existing, id) {
			continue
		}
		rel, err := records.NewIn(tx, collection)
		if err != nil {
			return nil, err
		}
		rel.Load(map[string]any{
			"documentId": id, "reverseDocumentId": d.Id,
			"userId": d.GetString("lastModifiedById"), "type": "backlink",
		})
		if err := tx.Save(rel); err != nil {
			return nil, err
		}
	}
	return linked, nil
}
