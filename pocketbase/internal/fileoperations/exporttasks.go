package fileoperations

// This file is FileOperationCreatedProcessor and ExportTask
// (server/queues/processors and server/queues/tasks). The formats' writers,
// ExportTask.loadDataAndExport, come from the packages that own the data.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
	"unicode/utf8"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// exportTasks are the tasks FileOperationCreatedProcessor schedules for an
// export, by format. A task with no writer has no handler, so its jobs
// wait in the queue until one is registered.
var exportTasks = map[string]string{
	"html":             "ExportHTMLZipTask",
	"outline-markdown": "ExportMarkdownZipTask",
	"okf":              "ExportOKFZipTask",
	"textbundle":       "ExportTextBundleZipTask",
	"json":             "ExportJSONTask",
}

// exportProps is the payload of an export task.
type exportProps struct {
	FileOperationID string `json:"fileOperationId"`
}

// exportCompleted is NotificationEventType.ExportCompleted, which users are
// subscribed to unless they turned it off.
const exportCompleted = "emails.export_completed"

// ExportWriter is ExportTask.loadDataAndExport for a format: it writes the
// export op of user to w as a zip.
type ExportWriter func(ctx context.Context, app core.App, op, user *core.Record, w io.Writer) error

// RegisterTasks registers FileOperationCreatedProcessor, and the export
// task of each format writers has a writer for.
func RegisterTasks(q *jobs.Queue, deps service.Deps, writers map[string]ExportWriter) {
	q.Processor("FileOperationCreatedProcessor", []string{"fileOperations.create"}, func(_ context.Context, app core.App, ev events.Event) error {
		op, err := app.FindRecordById(collectionName, ev.ModelID)
		if err != nil {
			return err
		}

		// Imports no longer go through file operations, so only exports
		// are dispatched.
		task, ok := exportTasks[op.GetString("format")]
		if op.GetString("type") != "export" || !ok {
			return nil
		}
		return q.EnqueueWith(app, task, exportProps{FileOperationID: op.Id}, jobs.Options{Key: "export:" + op.Id})
	})

	for format, write := range writers {
		e := &exporter{deps: deps, write: write}
		jobs.Define(q, exportTasks[format], jobs.TaskOptions{Priority: jobs.PriorityBackground, MaxAttempts: 1},
			func(ctx context.Context, app core.App, props exportProps) error {
				return e.perform(ctx, app, props.FileOperationID)
			})
	}
}

// exporter is ExportTask for one format.
type exporter struct {
	deps  service.Deps
	write ExportWriter
}

// perform is ExportTask.perform: it stores the export and notifies the
// user, updating the operation's state on the way. A failure marks the
// operation as failed and fails the job.
func (e *exporter) perform(ctx context.Context, app core.App, id string) error {
	rec, err := records.FindByPk(app, collectionName, id, false)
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
	ops, err := policy.LoadFileOperations(app, &policy.Actor{User: user}, []*core.Record{rec})
	if err != nil {
		return err
	}
	op := ops[0]

	if err = e.store(ctx, app, op, user); err != nil {
		if uerr := e.update(app, op, user, map[string]any{"state": "error", "error": truncateWithEllipsis(err.Error(), 255)}); uerr != nil {
			err = errors.Join(err, uerr)
		}
	}
	if subscribed(user, exportCompleted) {
		if nerr := e.createNotification(app, op.Record, user); nerr != nil {
			app.Logger().Error("Failed to create export notification", "fileOperationId", op.Id, "error", nerr)
		}
	}
	return err
}

// store writes the export to a temporary file and stores it at the
// operation's key.
func (e *exporter) store(ctx context.Context, app core.App, op *policy.FileOperation, user *core.Record) error {
	if err := e.update(app, op, user, map[string]any{"state": "creating"}); err != nil {
		return err
	}
	file, err := os.CreateTemp("", "export-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := e.write(ctx, app, op.Record, user, file); err != nil {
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

// update is ExportTask.updateFileOperation: it saves the changes without
// an audit event and publishes fileOperations.update with the operation as
// presented after the save, without storing it, as Event.schedule does.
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
		Data:      presentOne(op.Record, displayName(op), user),
		CreatedAt: time.Now().UTC(),
	})
}

// createNotification is ExportTask.createNotification: an in-app
// notification of the finished export, with the notifications.create
// event of the Notification model's create hook.
func (e *exporter) createNotification(app core.App, op, user *core.Record) error {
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
}

// subscribed is User.subscribedToEventType for an event the user is
// subscribed to by default.
func subscribed(user *core.Record, event string) bool {
	settings := map[string]any{}
	_ = user.UnmarshalJSONField("notificationSettings", &settings)
	v, ok := settings[event].(bool)
	return !ok || v
}

// truncateWithEllipsis is lodash's truncate: s cut to n characters, the
// last three of them "...".
func truncateWithEllipsis(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return truncate(s, n-3) + "..."
}
