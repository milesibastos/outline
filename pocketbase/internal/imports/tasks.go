package imports

// This file is APIImportTask (server/queues/tasks/APIImportTask.ts) and
// UploadAttachmentsForImportTask: the tasks that read an import's source,
// a few pages at a time, before ImportsProcessor saves what they read.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Task states (ImportTaskState) and phases (ImportTaskPhase).
const (
	taskCreated    = "created"
	taskInProgress = "in_progress"
	taskCompleted  = "completed"
	taskErrored    = "errored"
	taskCanceled   = "canceled"

	phaseBootstrap = "bootstrap"
	phasePage      = "page"
)

// pagesPerTask is PagePerImportTask: the most input items of a task.
const pagesPerTask = 3

// maxErrorLength is the longest error an import or task keeps.
const maxErrorLength = 255

// TaskItem is the part of an import task's input item that every importer
// has (BaseImportTaskInput). Importers add their own fields.
type TaskItem struct {
	ExternalID       string `json:"externalId"`
	ParentExternalID string `json:"parentExternalId,omitempty"`

	// RootExternalID is the root node the item descends from.
	RootExternalID string `json:"rootExternalId,omitempty"`

	// CollectionExternalID is RootExternalID on tasks queued before it
	// existed.
	CollectionExternalID string `json:"collectionExternalId,omitempty"`
}

// root is the root node the item descends from.
func (t TaskItem) root() string {
	if t.RootExternalID != "" {
		return t.RootExternalID
	}
	return t.CollectionExternalID
}

// Output is a page that a task read (an ImportTaskOutput item).
type Output struct {
	ExternalID string `json:"externalId"`
	Title      string `json:"title"`
	Icon       string `json:"icon,omitempty"`
	Color      string `json:"color,omitempty"`
	URLID      string `json:"urlId,omitempty"`
	Author     string `json:"author,omitempty"`

	// CreatedByID and CreatedByEmail are the original author's id and
	// email in the source, which the import maps to a user of the team.
	CreatedByID    string       `json:"createdById,omitempty"`
	CreatedByEmail string       `json:"createdByEmail,omitempty"`
	Content        content.Data `json:"content"`
	CreatedAt      *time.Time   `json:"createdAt,omitempty"`
	UpdatedAt      *time.Time   `json:"updatedAt,omitempty"`
	PublishedAt    *time.Time   `json:"publishedAt,omitempty"`
}

// Processed is ProcessOutput: what a task read, and the input of the tasks
// that read the pages it found.
type Processed struct {
	Output   []Output
	Children []json.RawMessage

	// Input, when set, replaces the task's input, as the JSON importer's
	// bootstrap adds the collections it found.
	Input []json.RawMessage
}

// Run is an import task as an importer processes it.
type Run struct {
	App    core.App
	Deps   service.Deps
	Files  *files.Imports
	Task   *core.Record
	Import *core.Record
}

// Creator is the import's creator, as the actor of the attachments the
// import creates.
func (run *Run) Creator() (*files.Actor, error) {
	user, err := run.App.FindRecordById("users", run.Import.GetString("createdById"))
	if err != nil {
		return nil, err
	}
	return &files.Actor{ID: user.Id, TeamID: user.GetString("teamId")}, nil
}

// Items decodes the task's input.
func (run *Run) Items(v any) error {
	return json.Unmarshal(records.JSON(run.Task, "input"), v)
}

// Importer is an import service's subclasses of ImportsProcessor and
// APIImportTask.
type Importer struct {
	Service string

	// Processor and Task are the names of the importer's processor and
	// task in Outline, which name their jobs.
	Processor, Task string

	// UploadPerPage creates an attachment for each remote file the output
	// of a task links, filled in the background, rather than leaving the
	// files to Finish (shouldUploadAttachmentsPerPage).
	UploadPerPage bool

	// TasksInput is buildTasksInput: the input items of the first tasks.
	// It runs outside a transaction, with no Task, as it may call the
	// source, and may set the import's input, which is saved with the
	// tasks.
	TasksInput func(ctx context.Context, run *Run) ([]json.RawMessage, error)

	// ProcessBootstrap and ProcessPage are processBootstrap and
	// processPage. An importer with ProcessBootstrap starts the import with
	// a bootstrap task, which reads the source as a whole, rather than with
	// page tasks (getInitialPhase).
	ProcessBootstrap, ProcessPage func(ctx context.Context, run *Run) (*Processed, error)

	// Finish, when set, runs once every task is done, before the import's
	// documents are saved (onAllTasksCompleted).
	Finish func(ctx context.Context, run *Run) error
}

// taskProps is the payload of an importer's task.
type taskProps struct {
	ImportTaskID string `json:"importTaskId"`
}

// uploadItem is an item of UploadAttachmentsForImportTask's payload.
type uploadItem struct {
	AttachmentID string `json:"attachmentId"`
	URL          string `json:"url"`
}

const uploadTask = "UploadAttachmentsForImportTask"

// concurrentUploads is how many files UploadAttachmentsForImportTask
// downloads at once.
const concurrentUploads = 5

// runner runs an importer's processor and task.
type runner struct {
	im    *Importer
	deps  service.Deps
	files *files.Imports
}

// RegisterTasks registers UploadAttachmentsForImportTask, and the
// processor and task of each importer, with the plugins' importers that
// are on (not nil). deps must have its defaults filled.
func RegisterTasks(app core.App, q *jobs.Queue, deps service.Deps, plugins ...*Importer) {
	attachments := files.NewImports(app, deps.Files, deps.Storage)
	jobs.Define(q, uploadTask, jobs.TaskOptions{MaxAttempts: 3}, func(ctx context.Context, _ core.App, items []uploadItem) error {
		return upload(ctx, attachments, items)
	})
	for _, im := range slices.Concat(importers, plugins) {
		if im == nil {
			continue
		}
		r := &runner{im: im, deps: deps, files: attachments}
		r.register(q)
	}
}

// importers are the importers of every service that has one.
var importers = []*Importer{jsonImporter, mdImporter, okfImporter, slabImporter}

func (r *runner) register(q *jobs.Queue) {
	q.ProcessorWith(r.im.Processor, []string{"imports.create", "imports.processed", "imports.delete"}, jobs.ProcessorOptions{
		ShouldQueue: func(app core.App, ev events.Event) bool {
			imp, err := records.FindByPk(app, Collection, ev.ModelID, true)
			return err == nil && imp != nil && imp.GetString("service") == r.im.Service
		},
		OnFailed: func(_ context.Context, app core.App, ev events.Event, _ error) {
			if err := r.processorFailed(app, ev); err != nil {
				app.Logger().Error("Failed to mark an import as errored", "importId", ev.ModelID, "error", err)
			}
		},
	}, r.process)

	jobs.Define(q, r.im.Task, jobs.TaskOptions{
		MaxAttempts: 3,
		Backoff:     time.Minute,
		OnFailed: func(_ context.Context, app core.App, job *jobs.Job, _ error) {
			var props taskProps
			if job.Decode(&props) != nil {
				return
			}
			if err := r.taskFailed(app, props.ImportTaskID); err != nil {
				app.Logger().Error("Failed to mark an import task as errored", "importTaskId", props.ImportTaskID, "error", err)
			}
		},
	}, func(ctx context.Context, app core.App, props taskProps) error {
		return r.perform(ctx, app, props.ImportTaskID)
	})
}

// schedule queues the importer's task for the import task.
func (r *runner) schedule(app core.App, taskID string) error {
	return r.deps.Jobs.Enqueue(app, r.im.Task, taskProps{ImportTaskID: taskID})
}

// finished reports whether the import has ended, or its tasks are all
// processed already (isFinished).
func finished(imp *core.Record) bool {
	state := imp.GetString("state")
	return state == policy.ImportProcessed || slices.Contains(policy.ImportTerminalStates, state)
}

// perform is APIImportTask.perform.
func (r *runner) perform(ctx context.Context, app core.App, taskID string) error {
	task, err := app.FindRecordById(TasksCollection, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		// The task went with its import.
		return nil
	}
	if err != nil {
		return err
	}
	imp, err := records.FindByPk(app, Collection, task.GetString("importId"), false)
	if err != nil || imp == nil {
		return err
	}
	if finished(imp) {
		if task.GetString("state") == taskCompleted {
			return nil
		}
		task.Set("state", taskCanceled)
		return app.Save(task)
	}

	run := &Run{App: app, Deps: r.deps, Files: r.files, Task: task, Import: imp}
	switch task.GetString("state") {
	case taskCreated:
		task.Set("state", taskInProgress)
		if err = app.Save(task); err == nil {
			err = r.processTask(ctx, run)
		}
	case taskInProgress:
		err = r.processTask(ctx, run)
	case taskCompleted:
		err = r.complete(ctx, run)
	}
	if err == nil {
		return nil
	}

	// The task is read again, as processTask changes it in a transaction
	// that may have rolled back: only the error is recorded.
	if failed, findErr := app.FindRecordById(TasksCollection, taskID); findErr == nil {
		failed.Set("error", truncateWithEllipsis(err.Error(), maxErrorLength))
		if saveErr := app.Save(failed); saveErr != nil {
			app.Logger().Error("Failed to save an import task's error", "importTaskId", taskID, "error", saveErr)
		}
	}

	// The task runs again, and stops at once, as its import has failed.
	if nonRetryable(err) {
		if failErr := r.taskFailed(app, taskID); failErr != nil {
			app.Logger().Error("Failed to mark an import task as errored", "importTaskId", taskID, "error", failErr)
		}
	}
	return err
}

// nonRetryable reports whether err is a fault of the source, as an API
// error of the 4xx class, which running the task again cannot fix.
func nonRetryable(err error) bool {
	var apiErr *api.Error
	return errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500
}

// taskFailed is APIImportTask.onFailed: the task and its import are
// errored with the task's error, unless the import has ended.
func (r *runner) taskFailed(app core.App, taskID string) error {
	return app.RunInTransaction(func(tx core.App) error {
		task, err := tx.FindRecordById(TasksCollection, taskID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		imp, err := records.FindByPk(tx, Collection, task.GetString("importId"), false)
		if err != nil || imp == nil || finished(imp) {
			return err
		}
		if task.GetString("state") != taskCompleted {
			task.Set("state", taskErrored)
			if err := tx.Save(task); err != nil {
				return err
			}
		}
		imp.Set("error", task.GetString("error"))
		imp.Set("state", policy.ImportErrored)
		return tx.WithContext(audited(imp, reqctx.EventOptions{})).Save(imp)
	})
}

// audited is the context of a write the import's creator makes
// (createContext({ user: import.createdBy })), audited with opts.
func audited(imp *core.Record, opts reqctx.EventOptions) context.Context {
	ctx := reqctx.WithActor(context.Background(), reqctx.Actor{UserID: imp.GetString("createdById"), TeamID: imp.GetString("teamId")})
	return reqctx.WithEvent(ctx, opts)
}

// processTask is onProcess: the task reads its pages, then saves what it
// read with the tasks of the pages it found, and runs again to schedule
// the next task.
func (r *runner) processTask(ctx context.Context, run *Run) error {
	process := r.im.ProcessPage
	if run.Task.GetString("phase") == phaseBootstrap {
		process = r.im.ProcessBootstrap
	}
	if process == nil {
		return errors.New(r.im.Task + " has no " + run.Task.GetString("phase") + " phase")
	}
	out, err := process(ctx, run)
	if err != nil {
		return err
	}
	if r.im.UploadPerPage {
		for i := range out.Output {
			if out.Output[i].Content, err = r.uploadAttachments(run, out.Output[i].Content, out.Output[i].ExternalID); err != nil {
				return err
			}
		}
	}

	task := run.Task
	err = run.App.RunInTransaction(func(tx core.App) error {
		if _, err := createTasks(tx, run.Import.Id, phasePage, out.Children); err != nil {
			return err
		}
		if out.Input != nil {
			task.Set("input", out.Input)
		}
		task.Set("output", out.Output)
		task.Set("state", taskCompleted)
		task.Set("error", "")
		if err := tx.Save(task); err != nil {
			return err
		}

		// The import is read again, as a save writes every field: a cancel
		// or a delete committed while the task ran is kept.
		imp, err := records.FindByPk(tx, Collection, run.Import.Id, true)
		if err != nil || imp == nil {
			return err
		}
		imp.Set("documentCount", imp.GetInt("documentCount")+len(out.Output))
		return tx.WithContext(audited(imp, reqctx.EventOptions{SkipPersist: true})).Save(imp)
	})
	if err != nil {
		return err
	}
	return r.schedule(run.App, task.Id)
}

// createTasks saves the input items as tasks of the import in the phase,
// pagesPerTask items each. Their ids are time-ordered, so that tasks
// created in the same millisecond still sort in the order they were made.
func createTasks(app core.App, importID, phase string, items []json.RawMessage) ([]*core.Record, error) {
	var created []*core.Record
	for chunk := range slices.Chunk(items, pagesPerTask) {
		task, err := records.NewIn(app, TasksCollection)
		if err != nil {
			return nil, err
		}
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		task.Id = id.String()
		task.Load(map[string]any{"state": taskCreated, "phase": phase, "input": chunk, "importId": importID})
		if err := app.Save(task); err != nil {
			return nil, err
		}
		created = append(created, task)
	}
	return created, nil
}

// complete is onCompletion: the next task of the import is scheduled, or,
// once every task is done, the import is processed, which saves its
// documents (imports.processed).
func (r *runner) complete(ctx context.Context, run *Run) error {
	next, err := nextTask(run.App, run.Import.Id)
	if err != nil {
		return err
	}
	if next != nil {
		return r.schedule(run.App, next.Id)
	}
	if r.im.Finish != nil {
		if err := r.im.Finish(ctx, run); err != nil {
			return err
		}
	}
	return run.App.RunInTransaction(func(tx core.App) error {
		imp, err := records.FindByPk(tx, Collection, run.Import.Id, false)

		// The import may have been canceled while the task ran.
		if err != nil || imp == nil || finished(imp) {
			return err
		}
		imp.Set("state", policy.ImportProcessed)
		return tx.WithContext(audited(imp, reqctx.EventOptions{Name: "processed"})).Save(imp)
	})
}

// nextTask returns the import's first task that has not run, or nil.
func nextTask(app core.App, importID string) (*core.Record, error) {
	var tasks []*core.Record
	err := app.RecordQuery(TasksCollection).
		Where(dbx.HashExp{"importId": importID, "state": taskCreated}).
		OrderBy("createdAt ASC", "id ASC").Limit(1).All(&tasks)
	if err != nil || len(tasks) == 0 {
		return nil, err
	}
	return tasks[0], nil
}

// uploadAttachments is APIImportTask.uploadAttachments: each remote file
// that the page's images, videos and attachments link gets a placeholder
// attachment of the import's creator, which UploadAttachmentsForImportTask
// fills, and the page links it instead.
func (r *runner) uploadAttachments(run *Run, data content.Data, externalID string) (content.Data, error) {
	sources := remoteFiles(data, r.deps.Files.URL)
	if len(sources) == 0 {
		return data, nil
	}
	actor, err := run.Creator()
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	var items []uploadItem
	for _, s := range sources {
		a, err := run.Files.Create(actor, files.ImportAttachment{ID: uuid.NewString(), Name: s.Name, DocumentID: externalID})
		if err != nil {
			return nil, err
		}
		ids[s.URL] = a.Id
		items = append(items, uploadItem{AttachmentID: a.Id, URL: s.URL})
	}

	// The files are not needed to save the page.
	if err := r.deps.Jobs.Enqueue(run.App, uploadTask, items); err != nil {
		run.App.Logger().Error("Failed to schedule the upload of an import's attachments", "externalId", externalID, "error", err)
	}
	return content.Apply(data, func(n map[string]any) {
		attrs, _ := n["attrs"].(map[string]any)
		switch n["type"] {
		case "attachment":
			href, _ := attrs["href"].(string)
			if id, ok := ids[href]; ok {
				attrs["href"] = files.RedirectURL(id)
				attrs["id"] = id
			}
		case "image", "video":
			src, _ := attrs["src"].(string)
			if id, ok := ids[src]; ok {
				attrs["src"] = files.RedirectURL(id)
			}
		}
	})
}

// remoteFile is a remote file that a page links, with the name its
// attachment gets.
type remoteFile struct{ URL, Name string }

// remoteFiles returns the files that the page's images, videos and
// attachments link and that can be downloaded, once each. baseURL is the
// server's, whose files are not downloaded.
func remoteFiles(data content.Data, baseURL string) []remoteFile {
	var out []remoteFile
	seen := map[string]bool{}
	_, _ = content.Apply(data, func(n map[string]any) {
		typ, _ := n["type"].(string)
		attrs, _ := n["attrs"].(map[string]any)
		var link, name string
		switch typ {
		case "attachment":
			link, _ = attrs["href"].(string)
			name, _ = attrs["title"].(string)
		case "image":
			link, _ = attrs["src"].(string)
			name, _ = attrs["alt"].(string)
		case "video":
			link, _ = attrs["src"].(string)
			name, _ = attrs["title"].(string)
		default:
			return
		}
		if seen[link] || !files.Downloadable(baseURL, link) {
			return
		}
		seen[link] = true
		if name = strings.TrimSpace(name); name == "" {
			name = typ
		}
		out = append(out, remoteFile{URL: link, Name: name})
	})
	return out
}

// upload is UploadAttachmentsForImportTask: the placeholders are filled
// from their URLs, a few at a time.
func upload(ctx context.Context, attachments *files.Imports, items []uploadItem) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		errs  []error
		slots = make(chan struct{}, concurrentUploads)
	)
	for _, item := range items {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := attachments.Upload(ctx, item.AttachmentID, item.URL); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
