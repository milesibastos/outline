package documents

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file holds the event processors and tasks that follow collection
// and document changes in the background.

// detachDraftsTask is DetachDraftsFromCollectionTask.
const detachDraftsTask = "DetachDraftsFromCollectionTask"

// DetachDraftsProps are the props of DetachDraftsFromCollectionTask.
type DetachDraftsProps struct {
	CollectionID string `json:"collectionId"`
	ActorID      string `json:"actorId"`
	IP           string `json:"ip"`
}

// JobKey is the task's jobId: one job per collection.
func (p DetachDraftsProps) JobKey() string { return "detach-drafts:" + p.CollectionID }

// RegisterProcessors registers CollectionsProcessor and
// DocumentArchivedProcessor, and DetachDraftsFromCollectionTask, on the
// queue.
func RegisterProcessors(q *jobs.Queue, deps service.Deps) {
	detach := jobs.Define(q, detachDraftsTask, jobs.TaskOptions{}, func(ctx context.Context, app core.App, p DetachDraftsProps) error {
		return DetachDrafts(ctx, app, deps, p)
	})
	q.Processor("CollectionsProcessor", []string{"collections.delete", "collections.archive"}, func(ctx context.Context, app core.App, ev events.Event) error {
		return collectionRemoved(app, detach, ev)
	})
	q.Processor("DocumentArchivedProcessor", []string{"documents.archive"}, documentArchived)
}

// collectionRemoved is CollectionsProcessor: once a collection is deleted
// or archived, its drafts are detached from it by a task, and it stops
// being the team's default collection.
func collectionRemoved(app core.App, detach jobs.Task[DetachDraftsProps], ev events.Event) error {
	if err := detach.Schedule(app, DetachDraftsProps{CollectionID: ev.CollectionID, ActorID: ev.ActorID, IP: ev.IP}); err != nil {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		team, err := records.FindByPk(tx, "teams", ev.TeamID, false)
		if err != nil || team == nil || team.GetString("defaultCollectionId") != ev.CollectionID {
			return err
		}
		// teamUpdater, as the actor, who may have been deleted since.
		actor, err := records.FindByPk(tx, "users", ev.ActorID, true)
		if err != nil {
			return err
		}
		if actor == nil {
			return errNoActor
		}
		ctx := reqctx.WithEvent(reqctx.WithActor(context.Background(), reqctx.Actor{UserID: actor.Id, TeamID: team.Id, IP: ev.IP}), reqctx.EventOptions{})
		team.Set("defaultCollectionId", "")
		return tx.SaveWithContext(ctx, team)
	})
}

// DetachDrafts is DetachDraftsFromCollectionTask: the drafts of a deleted
// or archived collection, deleted ones included, are moved out of it, to
// stay with their authors. Nothing happens when the collection is active
// again, or the actor is gone.
func DetachDrafts(ctx context.Context, app core.App, deps service.Deps, p DetachDraftsProps) error {
	c, err := records.FindByPk(app, "collections", p.CollectionID, true)
	if err != nil || c == nil || (c.GetString("deletedAt") == "" && c.GetString("archivedAt") == "") {
		return err
	}
	r, err := service.TaskRequest(ctx, app, deps, p.ActorID, p.IP, false)
	if err != nil || r == nil {
		return err
	}
	// The withDrafts scope, paranoid: false.
	var ids []string
	if err := app.DB().Select("id").From(documentsName).Where(dbx.HashExp{"outlineCollectionId": c.Id, "publishedAt": ""}).Column(&ids); err != nil {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		for _, id := range ids {
			// Loaded here, as detaching a draft reparents its children.
			d, err := tx.FindRecordById(documentsName, id)
			if err != nil {
				return err
			}
			if err := detachDraft(r, tx, d); err != nil {
				return err
			}
		}
		return nil
	})
}

// detachDraft is documentMover with collectionId null for a draft: it
// leaves its collection and its parent, its children move up to the top
// level, and pins of them all to the collection go.
func detachDraft(r *service.Request, tx core.App, d *core.Record) error {
	previousID := d.GetString("outlineCollectionId")
	d.Set("outlineCollectionId", "")
	d.Set("parentDocumentId", "")
	touch(r, d)

	children, err := childDocumentIDs(tx, d.Id, "")
	if err != nil {
		return err
	}
	if len(children) > 0 {
		// Document.update, which only sets updatedAt besides.
		params := dbx.Params{"parentDocumentId": "", "updatedAt": types.NowDateTime().String()}
		if _, err := tx.DB().Update(documentsName, params, dbx.In("id", list.ToInterfaceSlice(children)...)).Execute(); err != nil {
			return err
		}
	}
	moved := append(children, d.Id)
	pins := dbx.And(dbx.In("documentId", list.ToInterfaceSlice(moved)...), dbx.HashExp{"outlineCollectionId": previousID})
	if err := collections.DeletePins(r, tx, pins); err != nil {
		return err
	}
	event := reqctx.EventOptions{Name: "move", Data: map[string]any{"collectionIds": []string{}, "documentIds": moved}}
	return tx.SaveWithContext(r.Audited(event), d)
}

// documentArchived is DocumentArchivedProcessor: archiving a document
// removes it from the actor's starred documents.
func documentArchived(ctx context.Context, app core.App, ev events.Event) error {
	var star core.Record
	err := app.RecordQuery("stars").AndWhere(dbx.HashExp{"documentId": ev.DocumentID, "userId": ev.ActorID}).Limit(1).One(&star)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	ctx = reqctx.WithEvent(reqctx.WithActor(ctx, reqctx.Actor{UserID: ev.ActorID, TeamID: ev.TeamID, IP: ev.IP}), reqctx.EventOptions{})
	return app.DeleteWithContext(ctx, &star)
}

// errNoActor is User.findByPk with rejectOnEmpty for a missing actor.
var errNoActor = errors.New("the actor was not found")
