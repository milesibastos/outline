package documents

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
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

// RegisterTasks registers the documents' background tasks on q.
func RegisterTasks(q *jobs.Queue) {
	jobs.Define(q, emptyTrashTask, jobs.TaskOptions{}, func(ctx context.Context, app core.App, props EmptyTrashProps) error {
		_, err := PermanentlyDelete(ctx, app, q, props.DocumentIDs)
		return err
	})
}

// --- documents.empty_trash -------------------------------------------------

func (h *handlers) emptyTrash(r *service.Request, _ api.Body) error {
	// Read access alone does not allow a permanent delete, and the task
	// deletes without a policy check.
	q := query{
		where:         []dbx.Expression{dbx.NewExp("[[documents.deletedAt]] != ''"), readable(r.Actor.ID()), dbx.HashExp{"documents.template": false}},
		includeDrafts: true,
		withDeleted:   true,
	}
	docs, err := q.find(r, 0, -1)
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
		d, err := load(r, tx, id, "permanentDelete", true)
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
		deletedIDs := make([]string, len(docs))
		for i, d := range docs {
			deletedIDs[i] = d.Id
		}
		if err := deleteUnusedAttachments(tx, queue, docs, deletedIDs); err != nil {
			return err
		}
		_, err = tx.DB().Update(documentsName, dbx.Params{"parentDocumentId": ""},
			dbx.In("parentDocumentId", list.ToInterfaceSlice(deletedIDs)...)).Execute()
		if err != nil {
			return err
		}
		ctx := reqctx.WithoutEvent(ctx)
		for _, d := range docs {
			if err := tx.DeleteWithContext(ctx, d); err != nil {
				return err
			}
			deleted++
		}
		return nil
	})
	return deleted, err
}

// attachmentRedirectRe is attachmentRedirectRegex.
var attachmentRedirectRe = regexp.MustCompile(`(?i)/api/attachments\.redirect\?id=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)

// deleteUnusedAttachments schedules the deletion of the attachments that
// were uploaded to the documents or that their content links to, unless a
// document outside the batch mentions them: content is easily copied
// between documents.
func deleteUnusedAttachments(app core.App, queue service.Enqueuer, docs []*core.Record, batch []string) error {
	checked := map[string]bool{}
	for _, d := range docs {
		var ids []string
		err := app.DB().Select("id").From("attachments").
			Where(dbx.HashExp{"teamId": d.GetString("teamId")}).
			AndWhere(dbx.Or(dbx.HashExp{"documentId": d.Id}, dbx.In("id", list.ToInterfaceSlice(attachmentIDs(d))...))).
			Column(&ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if checked[id] {
				continue
			}
			checked[id] = true
			var used int
			err := app.DB().Select("count(*)").From(documentsName).
				Where(dbx.HashExp{"teamId": d.GetString("teamId")}).
				AndWhere(dbx.NotIn("id", list.ToInterfaceSlice(batch)...)).
				AndWhere(dbx.NewExp("instr([[text]], {:attachment}) > 0", dbx.Params{"attachment": id})).
				Row(&used)
			if err != nil {
				return err
			}
			if used > 0 {
				continue
			}
			props := files.DeleteAttachmentProps{TeamID: d.GetString("teamId"), AttachmentID: id}
			if err := queue.Enqueue(app, files.DeleteAttachmentTask, props); err != nil {
				return err
			}
		}
	}
	return nil
}

// attachmentIDs is ProsemirrorHelper.parseAttachmentIds: the attachments
// that the document's links, images, videos and attachment nodes point at.
func attachmentIDs(d *core.Record) []string {
	var doc pmNode
	if err := json.Unmarshal([]byte(d.GetString("content")), &doc); err != nil {
		return nil
	}
	var urls []string
	var walk func(n pmNode)
	walk = func(n pmNode) {
		for _, m := range n.Marks {
			if m.Type == "link" {
				urls = append(urls, m.Attrs.Href)
			}
		}
		switch n.Type {
		case "image", "video":
			urls = append(urls, n.Attrs.Src)
		case "attachment":
			urls = append(urls, n.Attrs.Href)
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	var ids []string
	for _, u := range urls {
		for _, m := range attachmentRedirectRe.FindAllStringSubmatch(u, -1) {
			if id := strings.ToLower(m[1]); !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// pmNode is the part of a ProseMirror node that holds links.
type pmNode struct {
	Type    string   `json:"type"`
	Attrs   pmAttrs  `json:"attrs"`
	Marks   []pmMark `json:"marks"`
	Content []pmNode `json:"content"`
}

type pmMark struct {
	Type  string  `json:"type"`
	Attrs pmAttrs `json:"attrs"`
}

type pmAttrs struct {
	Href string `json:"href"`
	Src  string `json:"src"`
}
