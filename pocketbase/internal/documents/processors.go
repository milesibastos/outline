package documents

import (
	"context"
	"database/sql"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file holds the event processors and tasks that follow collection
// and document changes in the background.

// DetachDraftsProps are the props of DetachDraftsFromCollectionTask.
type DetachDraftsProps struct {
	CollectionID string `json:"collectionId"`
	ActorID      string `json:"actorId"`
	IP           string `json:"ip"`
}

// JobKey is the task's jobId: one job per collection.
func (p DetachDraftsProps) JobKey() string { return "detach-drafts:" + p.CollectionID }

// RegisterProcessors registers CollectionsProcessor,
// DocumentArchivedProcessor, DetachDraftsFromCollectionTask and
// DuplicateCollectionDocumentsTask on the queue.
func RegisterProcessors(q *jobs.Queue, deps service.Deps) {
	h := &handlers{deps: deps}
	jobs.Define(q, collections.DuplicateDocumentsTask, jobs.TaskOptions{}, h.duplicateCollectionDocuments)
	detach := jobs.Define(q, "DetachDraftsFromCollectionTask", jobs.TaskOptions{}, DetachDrafts)
	q.Processor("CollectionsProcessor", []string{"collections.delete", "collections.archive"}, func(ctx context.Context, app core.App, ev events.Event) error {
		return collectionRemoved(ctx, app, detach, ev)
	})
	q.Processor("DocumentArchivedProcessor", []string{"documents.archive"}, documentArchived)
}

// DetachDrafts is DetachDraftsFromCollectionTask: the drafts of a deleted
// or archived collection, deleted ones included, leave it (documentMover
// with no collection), so they stay with their authors. Nothing happens
// when the collection is active again, or the actor is gone. The
// collection and its drafts are read in the transaction, so a restore or a
// publish that committed before it is seen.
func DetachDrafts(ctx context.Context, app core.App, p DetachDraftsProps) error {
	return app.RunInTransaction(func(tx core.App) error {
		c, err := records.FindByPk(tx, "collections", p.CollectionID, true)
		if err != nil || c == nil || (c.GetString("deletedAt") == "" && c.GetString("archivedAt") == "") {
			return err
		}
		r, err := taskRequest(ctx, tx, p.ActorID, p.IP, false)
		if err != nil || r == nil {
			return err
		}

		// The withDrafts scope, paranoid: false.
		var ids []string
		if err := tx.DB().Select("id").From(documentsName).Where(dbx.HashExp{"outlineCollectionId": c.Id, "publishedAt": ""}).Column(&ids); err != nil {
			return err
		}
		for _, id := range ids {
			// Loaded here, as detaching a draft reparents its children.
			d, err := tx.FindRecordById(documentsName, id)
			if err != nil {
				return err
			}
			if _, _, err := move(r, tx, d, nil, "", nil); err != nil {
				return err
			}
		}
		return nil
	})
}

// errNoActor is User.findByPk with rejectOnEmpty for a missing actor.
var errNoActor = errors.New("the actor was not found")

// taskRequest is the Request of a task or processor acting as the user
// actorID, as createContext({ user, ip }): its writes are audited for the
// user. It is nil when the user is not found, deleted users only being
// found withDeleted. It has no RequestEvent, as nothing is sent back.
func taskRequest(ctx context.Context, app core.App, actorID, ip string, withDeleted bool) (*service.Request, error) {
	user, err := records.FindByPk(app, "users", actorID, withDeleted)
	if err != nil || user == nil {
		return nil, err
	}
	actor, err := policy.ActorFor(app, user)
	if err != nil {
		return nil, err
	}
	ctx = reqctx.WithActor(ctx, reqctx.Actor{UserID: user.Id, TeamID: actor.TeamID(), IP: ip})
	return &service.Request{Actor: actor, Ctx: ctx}, nil
}

// collectionRemoved is CollectionsProcessor: once a collection is deleted
// or archived, its drafts are detached from it by a task, and it stops
// being the team's default collection (teamUpdater, as the actor).
func collectionRemoved(ctx context.Context, app core.App, detach jobs.Task[DetachDraftsProps], ev events.Event) error {
	if err := detach.Schedule(app, DetachDraftsProps{CollectionID: ev.CollectionID, ActorID: ev.ActorID, IP: ev.IP}); err != nil {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		team, err := records.FindByPk(tx, "teams", ev.TeamID, false)
		if err != nil || team == nil || team.GetString("defaultCollectionId") != ev.CollectionID {
			return err
		}
		r, err := taskRequest(ctx, tx, ev.ActorID, ev.IP, true)
		if err != nil {
			return err
		}
		if r == nil {
			return errNoActor
		}
		team.Set("defaultCollectionId", "")
		return tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(team)
	})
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
	r, err := taskRequest(ctx, app, ev.ActorID, ev.IP, false)
	if err != nil {
		return err
	}
	if r == nil {
		return errNoActor
	}
	return app.WithContext(r.Audited(reqctx.EventOptions{})).Delete(&star)
}
