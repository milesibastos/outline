package documents

import (
	"context"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// This file is the trash: documents.empty_trash, the permanent branch of
// documents.delete, documentPermanentDeleter and EmptyTrashTask.

// emptyTrashTask is the Node task name.
const emptyTrashTask = "EmptyTrashTask"

// EmptyTrashProps is EmptyTrashTask's payload.
type EmptyTrashProps struct {
	DocumentIDs []string `json:"documentIds"`
}

// emptyTrashBatch is how many documents EmptyTrashTask deletes per
// transaction, as findAllInBatches' batchLimit in Outline. Each batch
// commits on its own, so SQLite's write lock is not held for the whole
// trash.
const emptyTrashBatch = 100

// RegisterTasks registers the documents' background tasks and
// DocumentMovedProcessor on q.
func RegisterTasks(q *jobs.Queue) {
	q.ProcessorIf("DocumentMovedProcessor", []string{"documents.move", "documents.restore", "documents.unarchive"}, changesPlace, DocumentMoved)
	jobs.Define(q, emptyTrashTask, jobs.TaskOptions{}, func(ctx context.Context, app core.App, props EmptyTrashProps) error {
		for batch := range slices.Chunk(props.DocumentIDs, emptyTrashBatch) {
			if _, err := PermanentlyDelete(ctx, app, q, batch); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- documents.empty_trash -------------------------------------------------

func (h *handlers) emptyTrash(r *service.Request, _ api.Body) error {
	// Read access alone does not allow a permanent delete, and the task
	// deletes without a policy check.
	docs, err := trash().find(r, 0, -1)
	if err != nil {
		return err
	}
	var ids []string
	for _, d := range docs {
		if policy.CanDocument(r.Actor, "permanentDelete", d) {
			ids = append(ids, d.Id)
		}
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if len(ids) > 0 {
			if err := h.deps.Jobs.Enqueue(tx, emptyTrashTask, EmptyTrashProps{DocumentIDs: ids}); err != nil {
				return err
			}
		}

		// The event belongs to no document: Outline leaves its model empty,
		// here it is the workspace.
		ctx := r.Audited(reqctx.EventOptions{Namespace: documentsName, Name: "empty_trash"})
		return events.Record(ctx, tx, h.deps.Events, r.Actor.Team, "empty_trash", nil)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// permanentDelete is the permanent branch of documents.delete.
func (h *handlers) permanentDelete(r *service.Request, id string) error {
	return r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := Load(r, tx, id, "permanentDelete", true)
		if err != nil {
			return err
		}
		if _, err := PermanentlyDelete(r.Ctx, tx, h.deps.Jobs, []string{d.Id}); err != nil {
			return err
		}
		ctx := r.Audited(reqctx.EventOptions{Name: "permanent_delete", Data: map[string]any{"title": d.GetString("title")}})
		return events.Record(ctx, tx, h.deps.Events, d.Record, "permanent_delete", nil)
	})
}

// PermanentlyDelete is documentPermanentDeleter: it deletes the documents
// of ids that are in the trash, with the rows that cascade from them, and
// schedules the deletion of their attachments that no other document
// references. Their children are detached first, so that they are not
// deleted with them. It returns how many documents it deleted.
func PermanentlyDelete(ctx context.Context, app core.App, queue service.Enqueuer, ids []string) (int, error) {
	deleted := 0
	err := app.RunInTransaction(func(tx core.App) error {
		var docs []*core.Record
		err := tx.RecordQuery(documentsName).
			AndWhere(dbx.In("id", list.ToInterfaceSlice(ids)...)).
			AndWhere(dbx.NewExp("[[deletedAt]] != ''")).
			All(&docs)
		if err != nil || len(docs) == 0 {
			return err
		}
		deletedIDs := make([]any, len(docs))
		for i, d := range docs {
			deletedIDs[i] = d.Id
		}
		if err := deleteUnusedAttachments(tx, queue, docs, deletedIDs); err != nil {
			return err
		}
		_, err = tx.DB().Update(documentsName, dbx.Params{"parentDocumentId": "", "updatedAt": now()},
			dbx.In("parentDocumentId", deletedIDs...)).Execute()
		if err != nil {
			return err
		}
		ctx := reqctx.WithoutEvent(ctx)
		for _, d := range docs {
			if err := tx.WithContext(ctx).Delete(d); err != nil {
				return err
			}
		}
		deleted = len(docs)
		return nil
	})
	return deleted, err
}

// deleteUnusedAttachments schedules the deletion of the attachments that
// were uploaded to the documents or that their content links to, unless a
// document outside the batch mentions them: content is easily copied
// between documents. Like Outline, a mention is a match in the search
// index, here the phrase of the id's parts.
func deleteUnusedAttachments(app core.App, queue service.Enqueuer, docs []*core.Record, batch []any) error {
	byTeam := map[string][]*core.Record{}
	for _, d := range docs {
		byTeam[d.GetString("teamId")] = append(byTeam[d.GetString("teamId")], d)
	}
	for teamID, docs := range byTeam {
		var uploadedTo, linked []any
		for _, d := range docs {
			uploadedTo = append(uploadedTo, d.Id)
			for _, id := range content.AttachmentIDs(content.Data(d.GetString("content"))) {
				linked = append(linked, id)
			}
		}
		var ids []string
		err := app.DB().Select("id").From("attachments").
			Where(dbx.HashExp{"teamId": teamID}).
			AndWhere(dbx.Or(dbx.In("documentId", uploadedTo...), dbx.In("id", linked...))).
			Column(&ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			var used int
			err := app.DB().Select("count(*)").From("_documents_fts").
				InnerJoin("_documents_search_ids m", dbx.NewExp("[[m.rid]] = [[_documents_fts.rowid]]")).
				InnerJoin(documentsName+" d", dbx.NewExp("[[d.id]] = [[m.id]]")).
				Where(dbx.NewExp("_documents_fts MATCH {:match}", dbx.Params{"match": `"` + id + `"`})).
				AndWhere(dbx.HashExp{"d.teamId": teamID}).
				AndWhere(dbx.NotIn("d.id", batch...)).
				Row(&used)
			if err != nil {
				return err
			}
			if used > 0 {
				continue
			}
			props := files.DeleteAttachmentProps{TeamID: teamID, AttachmentID: id}
			if err := queue.Enqueue(app, files.DeleteAttachmentTask, props); err != nil {
				return err
			}
		}
	}
	return nil
}
