package imports

// Mirrors server/queues/tasks/APIImportTask.test.ts, with a stub importer
// as TestImportTask, and JSONImportsProcessor.test.ts.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/records"
)

type taskFixture struct {
	app    core.App
	deps   service.Deps
	jobs   *testutil.Jobs
	events *testutil.Events
	team   *core.Record
	admin  *core.Record
}

func newTaskFixture(t *testing.T) *taskFixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	cfg := files.Config{SecretKey: "secret", URL: "https://outline.test", KeyPrefix: "outline"}
	cfg.WithDefaults()
	f := &taskFixture{app: app, jobs: &testutil.Jobs{}, events: &testutil.Events{}}
	f.deps = service.Deps{
		Content: stub, Collab: stub, Jobs: f.jobs, Events: f.events, Files: &cfg,
		Storage: files.NewStorage(app, cfg.KeyPrefix),
	}.WithDefaults(app)
	events.Register(app, f.deps.Events, collections.Audited...)
	collections.Register(app, f.deps)
	documents.Register(app, f.deps)
	Register(app, f.deps)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	return f
}

// imp is buildImport: an import of the admin's.
func (f *taskFixture) imp(t *testing.T, data map[string]any) *core.Record {
	t.Helper()
	rec := map[string]any{
		"name": "Test", "service": "json", "state": policy.ImportInProgress,
		"input": []any{map[string]any{"externalId": uuid.NewString()}}, "createdById": f.admin.Id, "teamId": f.team.Id,
	}
	for k, v := range data {
		rec[k] = v
	}
	return testutil.Save(t, f.app, Collection, rec)
}

// task saves a page task of the import in the state.
func (f *taskFixture) task(t *testing.T, imp *core.Record, state string) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, TasksCollection, map[string]any{
		"state": state, "phase": phasePage, "importId": imp.Id,
		"input": []any{map[string]any{"externalId": uuid.NewString()}},
	})
}

func (f *taskFixture) reload(t *testing.T, rec *core.Record) *core.Record {
	t.Helper()
	out, err := f.app.FindRecordById(rec.Collection().Name, rec.Id)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// stubRunner runs an importer whose pages have no output, like
// TestImportTask, with finish as its onAllTasksCompleted.
func (f *taskFixture) stubRunner(finish func(ctx context.Context, run *Run) error) *runner {
	im := &Importer{
		Service: "json", Processor: "TestImportsProcessor", Task: "TestImportTask",
		ProcessPage: func(context.Context, *Run) (*Processed, error) { return &Processed{}, nil },
		Finish:      finish,
	}
	return &runner{im: im, deps: f.deps, files: files.NewImports(f.app, f.deps.Files, f.deps.Storage)}
}

func TestTaskCompletionMarksTheImportAsProcessed(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, nil)
	task := f.task(t, imp, taskCompleted)
	if err := f.stubRunner(nil).perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	if got := f.reload(t, imp).GetString("state"); got != policy.ImportProcessed {
		t.Fatalf("state = %q", got)
	}
	if !f.events.Has("imports.processed") {
		t.Fatal("imports.processed was not published")
	}
}

func TestTaskCompletionKeepsACancelThatCommitsWhileTheTaskRuns(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, nil)
	task := f.task(t, imp, taskCompleted)
	r := f.stubRunner(func(_ context.Context, run *Run) error {
		testutil.Set(t, run.App, f.reload(t, imp), "state", policy.ImportCanceled)
		return nil
	})
	if err := r.perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	if got := f.reload(t, imp).GetString("state"); got != policy.ImportCanceled {
		t.Fatalf("state = %q", got)
	}
}

// A cancel or a delete committed while the task reads its pages is kept
// when the task saves what it read.
func TestTaskProcessingKeepsACancelThatCommitsWhileTheTaskRuns(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, nil)
	task := f.task(t, imp, taskCreated)
	r := f.stubRunner(nil)
	r.im.ProcessPage = func(_ context.Context, run *Run) (*Processed, error) {
		canceled := f.reload(t, imp)
		canceled.Set("deletedAt", types.NowDateTime())
		testutil.Set(t, run.App, canceled, "state", policy.ImportCanceled)
		return &Processed{Output: []Output{{ExternalID: "a", Title: "A", Content: content.Empty}}}, nil
	}
	if err := r.perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	imp, task = f.reload(t, imp), f.reload(t, task)
	if imp.GetString("state") != policy.ImportCanceled || imp.GetDateTime("deletedAt").IsZero() || imp.GetInt("documentCount") != 1 {
		t.Fatalf("import = %q, deletedAt = %q, documentCount = %d", imp.GetString("state"), imp.GetString("deletedAt"), imp.GetInt("documentCount"))
	}
	if task.GetString("state") != taskCompleted {
		t.Fatalf("task = %q", task.GetString("state"))
	}
}

// A task whose save rolls back records only its error, so that it runs
// again rather than being taken as completed.
func TestTaskWhoseSaveRollsBackIsNotCompleted(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, nil)
	task := f.task(t, imp, taskCreated)
	r := f.stubRunner(nil)
	r.im.ProcessPage = func(context.Context, *Run) (*Processed, error) {
		return &Processed{
			Output:   []Output{{ExternalID: "a", Title: "A", Content: content.Empty}},
			Children: []json.RawMessage{mustJSON(TaskItem{ExternalID: uuid.NewString()})},
		}, nil
	}
	f.app.OnRecordUpdate(Collection).BindFunc(func(e *core.RecordEvent) error {
		if e.Record.GetInt("documentCount") > 0 {
			return errors.New("Boom")
		}
		return e.Next()
	})
	if err := r.perform(context.Background(), f.app, task.Id); err == nil {
		t.Fatal("expected an error")
	}
	task = f.reload(t, task)
	if task.GetString("state") != taskInProgress || task.GetString("error") != "Boom" || records.JSON(task, "output") != nil {
		t.Fatalf("task = %q (%q), output = %s", task.GetString("state"), task.GetString("error"), records.JSON(task, "output"))
	}
	if n := testutil.Count(t, f.app, TasksCollection); n != 1 {
		t.Fatalf("tasks = %d", n)
	}
}

func TestTaskFailureMarksTheTaskAndImportAsErrored(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, nil)
	task := f.task(t, imp, taskInProgress)
	testutil.Set(t, f.app, task, "error", "Boom")
	if err := f.stubRunner(nil).taskFailed(f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	imp, task = f.reload(t, imp), f.reload(t, task)
	if task.GetString("state") != taskErrored || imp.GetString("state") != policy.ImportErrored || imp.GetString("error") != "Boom" {
		t.Fatalf("task = %q, import = %q (%q)", task.GetString("state"), imp.GetString("state"), imp.GetString("error"))
	}
}

func TestTaskFailureDoesNotChangeACanceledImport(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, map[string]any{"state": policy.ImportCanceled})
	task := f.task(t, imp, taskInProgress)
	if err := f.stubRunner(nil).taskFailed(f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	imp, task = f.reload(t, imp), f.reload(t, task)
	if imp.GetString("state") != policy.ImportCanceled || task.GetString("state") != taskInProgress {
		t.Fatalf("task = %q, import = %q", task.GetString("state"), imp.GetString("state"))
	}
}

// The processor's failure keeps the outcome of an import that ended, such
// as a cancel committed while it ran.
func TestProcessorFailureDoesNotChangeACanceledImport(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, map[string]any{"state": policy.ImportCanceled})
	if err := f.stubRunner(nil).processorFailed(f.app, events.Event{Name: "imports.processed", ModelID: imp.Id}); err != nil {
		t.Fatal(err)
	}
	if got := f.reload(t, imp).GetString("state"); got != policy.ImportCanceled {
		t.Fatalf("state = %q", got)
	}
}

// An upload saves only the file's size and type: a move of the attachment
// to its document, committed while the file downloaded, is kept.
func TestUploadKeepsAMoveMadeWhileTheFileDownloads(t *testing.T) {
	f := newTaskFixture(t)
	cfg := *f.deps.Files
	pageID, documentID := uuid.NewString(), uuid.NewString()
	var attachmentID string
	cfg.FetchClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		if _, err := f.app.DB().Update("attachments", dbx.Params{"documentId": documentID}, dbx.HashExp{"id": attachmentID}).Execute(); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(strings.NewReader("pixels"))}, nil
	})}
	im := files.NewImports(f.app, &cfg, f.deps.Storage)
	actor := &files.Actor{ID: f.admin.Id, TeamID: f.team.Id}
	rec, err := im.Create(actor, files.ImportAttachment{ID: uuid.NewString(), Name: "a.png", DocumentID: pageID})
	if err != nil {
		t.Fatal(err)
	}
	attachmentID = rec.Id
	if err := im.Upload(context.Background(), rec.Id, "https://example.com/a.png"); err != nil {
		t.Fatal(err)
	}
	rec = f.reload(t, rec)
	if rec.GetString("documentId") != documentID || rec.GetInt("size") != len("pixels") {
		t.Fatalf("attachment = %v", rec.FieldsData())
	}
}

// roundTripFunc is an http.RoundTripper of a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestTaskFailureDoesNotChangeACompletedTask(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, nil)
	task := f.task(t, imp, taskCompleted)
	if err := f.stubRunner(nil).taskFailed(f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	imp, task = f.reload(t, imp), f.reload(t, task)
	if task.GetString("state") != taskCompleted || imp.GetString("state") != policy.ImportErrored {
		t.Fatalf("task = %q, import = %q", task.GetString("state"), imp.GetString("state"))
	}
}

// Beyond the Node tests: a task whose import has ended is canceled, and a
// failure of the source fails the import at once.

func TestTaskOfAFinishedImportIsCanceled(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, map[string]any{"state": policy.ImportCanceled})
	task := f.task(t, imp, taskCreated)
	if err := f.stubRunner(nil).perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	if got := f.reload(t, task).GetString("state"); got != taskCanceled {
		t.Fatalf("state = %q", got)
	}
}

func TestTaskWithAnInvalidSourceFailsTheImport(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, nil)
	task := f.task(t, imp, taskCreated)
	r := f.stubRunner(nil)
	r.im.ProcessPage = func(context.Context, *Run) (*Processed, error) {
		return nil, importError("The file is not a valid zip archive")
	}
	if err := r.perform(context.Background(), f.app, task.Id); err == nil {
		t.Fatal("expected an error")
	}
	imp, task = f.reload(t, imp), f.reload(t, task)
	if task.GetString("state") != taskErrored || imp.GetString("state") != policy.ImportErrored || imp.GetString("error") != "The file is not a valid zip archive" {
		t.Fatalf("task = %q, import = %q (%q)", task.GetString("state"), imp.GetString("state"), imp.GetString("error"))
	}
}

func TestTaskProcessesItsPagesAndCreatesTheNextTasks(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, nil)
	task := f.task(t, imp, taskCreated)
	r := f.stubRunner(nil)
	r.im.ProcessPage = func(context.Context, *Run) (*Processed, error) {
		var children []json.RawMessage
		for range 4 {
			children = append(children, mustJSON(TaskItem{ExternalID: uuid.NewString()}))
		}
		return &Processed{Output: []Output{{ExternalID: "a", Title: "A", Content: content.Empty}}, Children: children}, nil
	}
	if err := r.perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	if got := f.reload(t, task).GetString("state"); got != taskCompleted {
		t.Fatalf("state = %q", got)
	}
	if got := f.reload(t, imp).GetInt("documentCount"); got != 1 {
		t.Fatalf("documentCount = %d", got)
	}

	// Four pages make two tasks of at most three.
	if n := testutil.Count(t, f.app, TasksCollection); n != 3 {
		t.Fatalf("tasks = %d", n)
	}
	if scheduled := f.jobs.Named("TestImportTask"); len(scheduled) != 1 || scheduled[0].(taskProps).ImportTaskID != task.Id {
		t.Fatalf("scheduled = %v", scheduled)
	}
}

func TestProcessorErrorsAnImportWithNoInput(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, map[string]any{"input": []any{}, "state": policy.ImportCreated})
	r := &runner{im: jsonImporter, deps: f.deps}
	if err := r.process(context.Background(), f.app, events.Event{Name: "imports.create", ModelID: imp.Id, TeamID: f.team.Id, ActorID: f.admin.Id}); err != nil {
		t.Fatal(err)
	}
	imp = f.reload(t, imp)
	if imp.GetString("state") != policy.ImportErrored || imp.GetString("error") != "Nothing to import" {
		t.Fatalf("import = %q (%q)", imp.GetString("state"), imp.GetString("error"))
	}
	if n := testutil.Count(t, f.app, TasksCollection); n != 0 {
		t.Fatalf("tasks = %d", n)
	}
}

// imports.create that runs again once the import started creates no more
// tasks.
func TestProcessorCreatesTheTasksOfAnImportOnce(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, map[string]any{"scratch": map[string]any{"storageKey": "uploads/export.zip"}, "state": policy.ImportCreated})
	r := &runner{im: jsonImporter, deps: f.deps}
	ev := events.Event{Name: "imports.create", ModelID: imp.Id, TeamID: f.team.Id, ActorID: f.admin.Id}
	for range 2 {
		if err := r.process(context.Background(), f.app, ev); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.reload(t, imp).GetString("state"); got != policy.ImportInProgress {
		t.Fatalf("state = %q", got)
	}
	if n := testutil.Count(t, f.app, TasksCollection); n != 1 {
		t.Fatalf("tasks = %d", n)
	}
}

// An importer that uploads per page gets a placeholder attachment for each
// remote file its pages link, which the page links instead, and a job that
// fills them. Paths within the source and the server's own files stay.
func TestTaskProcessingUploadsRemoteFilesPerPage(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.imp(t, nil)
	task := f.task(t, imp, taskCreated)
	page := content.Data(`{"type":"doc","content":[
		{"type":"image","attrs":{"src":"https://example.com/a.png","alt":"Diagram"}},
		{"type":"image","attrs":{"src":"https://example.com/a.png"}},
		{"type":"image","attrs":{"src":"images/local.png"}},
		{"type":"image","attrs":{"src":"https://outline.test/api/attachments.redirect?id=x"}},
		{"type":"attachment","attrs":{"href":"https://example.com/f.pdf","title":"Spec"}}
	]}`)
	pageID := uuid.NewString()
	r := f.stubRunner(nil)
	r.im.UploadPerPage = true
	r.im.ProcessPage = func(context.Context, *Run) (*Processed, error) {
		return &Processed{Output: []Output{{ExternalID: pageID, Title: "Page", Content: page}}}, nil
	}
	if err := r.perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}

	uploads := f.jobs.Named(uploadTask)
	if len(uploads) != 1 {
		t.Fatalf("upload jobs = %d", len(uploads))
	}
	items := uploads[0].([]uploadItem)
	if len(items) != 2 || items[0].URL != "https://example.com/a.png" || items[1].URL != "https://example.com/f.pdf" {
		t.Fatalf("items = %+v", items)
	}
	image, err := f.app.FindRecordById("attachments", items[0].AttachmentID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(image.GetString("key"), "/Diagram") || image.GetString("documentId") != pageID || image.GetInt("size") != 0 {
		t.Fatalf("image attachment = %v", image.FieldsData())
	}

	var outputs []Output
	if err := json.Unmarshal(records.JSON(f.reload(t, task), "output"), &outputs); err != nil {
		t.Fatal(err)
	}
	var nodes []map[string]any
	_, _ = content.Apply(outputs[0].Content, func(n map[string]any) {
		if n["type"] != "doc" {
			nodes = append(nodes, n)
		}
	})
	attr := func(i int, key string) any { return nodes[i]["attrs"].(map[string]any)[key] }
	imageURL := files.RedirectURL(items[0].AttachmentID)
	if attr(0, "src") != imageURL || attr(1, "src") != imageURL || attr(2, "src") != "images/local.png" ||
		attr(3, "src") != "https://outline.test/api/attachments.redirect?id=x" {
		t.Fatalf("images = %v %v %v %v", attr(0, "src"), attr(1, "src"), attr(2, "src"), attr(3, "src"))
	}
	if attr(4, "href") != files.RedirectURL(items[1].AttachmentID) || attr(4, "id") != items[1].AttachmentID {
		t.Fatalf("attachment = %v", nodes[4]["attrs"])
	}
}
