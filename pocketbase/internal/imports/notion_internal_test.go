package imports

// Mirrors plugins/notion/server/tasks/NotionAPIImportTask.test.ts, and
// covers NotionImportsProcessor.buildTasksInput and the pages the import
// leaves out.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/notion"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/records"
)

const notionSecretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeNotion answers the importer's calls, as the Node tests mock
// NotionClient.prototype.
type fakeNotion struct {
	mu        sync.Mutex
	token     string
	roots     []notion.Page
	pages     func(id string) (*notion.PageContent, error)
	databases func(id string) (*notion.DatabaseContent, error)
	fetched   []string
}

func (n *fakeNotion) FetchRootPages(context.Context) ([]notion.Page, error) { return n.roots, nil }

func (n *fakeNotion) FetchPage(_ context.Context, id string, _ int) (*notion.PageContent, error) {
	n.mu.Lock()
	n.fetched = append(n.fetched, id)
	n.mu.Unlock()
	return n.pages(id)
}

func (n *fakeNotion) FetchDatabase(_ context.Context, id string, _ int) (*notion.DatabaseContent, error) {
	return n.databases(id)
}

// notionRunner runs the Notion importer of an import of the admin's
// integration, whose token the fake records.
func (f *taskFixture) notionRunner(t *testing.T, fake *fakeNotion) (*runner, *core.Record) {
	t.Helper()
	f.deps.SecretKey = notionSecretKey
	authn, err := integrations.SaveAuthentication(f.app, notionSecretKey, map[string]any{
		"service": notion.Service, "userId": f.admin.Id, "teamId": f.team.Id, "token": "notion-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	integration := testutil.Save(t, f.app, integrations.Collection, map[string]any{
		"service": notion.Service, "type": policy.IntegrationTypeImport, "teamId": f.team.Id, "userId": f.admin.Id,
		"authenticationId": authn.Id, "settings": map[string]any{"externalWorkspace": map[string]any{"id": "ws", "name": "Acme"}},
	})
	n := &notionImporter{client: func(_ *Run, token string) notionAPI {
		fake.token = token
		return fake
	}}
	r := &runner{im: n.importer(), deps: f.deps, files: files.NewImports(f.app, f.deps.Files, f.deps.Storage)}
	return r, integration
}

func (f *taskFixture) notionImport(t *testing.T, integration *core.Record, data map[string]any) *core.Record {
	t.Helper()
	data["service"], data["integrationId"] = notion.Service, integration.Id
	return f.imp(t, data)
}

// notionTask saves a page task of the import with the items.
func (f *taskFixture) notionTask(t *testing.T, imp *core.Record, items ...notionTaskItem) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, TasksCollection, map[string]any{
		"state": taskInProgress, "phase": phasePage, "importId": imp.Id, "input": items,
	})
}

func pageItem(id string, ancestors ...string) notionTaskItem {
	return notionTaskItem{TaskItem: TaskItem{ExternalID: id}, Type: notion.TypePage, AncestorExternalIDs: ancestors}
}

func childPage(id string) notion.Block {
	return notion.Block{"object": "block", "id": id, "type": "child_page", "has_children": false, "child_page": map[string]any{"title": id}}
}

func pageWith(blocks ...notion.Block) func(string) (*notion.PageContent, error) {
	return func(string) (*notion.PageContent, error) {
		return &notion.PageContent{PageInfo: notion.PageInfo{Title: "Page"}, Blocks: blocks}, nil
	}
}

// createdTasks are the import's tasks that have not run, with their input.
func (f *taskFixture) createdTasks(t *testing.T, imp *core.Record) [][]notionTaskItem {
	t.Helper()
	var tasks []*core.Record
	if err := f.app.RecordQuery(TasksCollection).Where(dbx.HashExp{"importId": imp.Id, "state": taskCreated}).All(&tasks); err != nil {
		t.Fatal(err)
	}
	out := make([][]notionTaskItem, len(tasks))
	for i, task := range tasks {
		if err := json.Unmarshal(records.JSON(task, "input"), &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestNotionTaskDoesNotQueueAPageThatListsItself(t *testing.T) {
	f := newTaskFixture(t)
	pageID, childID := uuid.NewString(), uuid.NewString()
	r, integration := f.notionRunner(t, &fakeNotion{pages: pageWith(childPage(pageID), childPage(childID))})
	imp := f.notionImport(t, integration, map[string]any{})
	task := f.notionTask(t, imp, pageItem(pageID))

	if err := r.perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	tasks := f.createdTasks(t, imp)
	want := notionTaskItem{TaskItem: TaskItem{ExternalID: childID, ParentExternalID: pageID, RootExternalID: pageID}, Type: notion.TypePage, AncestorExternalIDs: []string{pageID}}
	if len(tasks) != 1 || len(tasks[0]) != 1 || string(mustJSON(tasks[0][0])) != string(mustJSON(want)) {
		t.Fatalf("tasks %s", mustJSON(tasks))
	}
	if n := len(f.jobs.Named("NotionAPIImportTask")); n != 1 {
		t.Fatalf("scheduled %d", n)
	}
}

func TestNotionTaskDoesNotQueueAnAncestorOrARepeatedChild(t *testing.T) {
	f := newTaskFixture(t)
	rootID, pageID, childID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	r, integration := f.notionRunner(t, &fakeNotion{pages: pageWith(childPage(rootID), childPage(childID), childPage(childID))})
	imp := f.notionImport(t, integration, map[string]any{})
	task := f.notionTask(t, imp, pageItem(pageID, rootID))

	if err := r.perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	tasks := f.createdTasks(t, imp)
	if len(tasks) != 1 || len(tasks[0]) != 1 || tasks[0][0].ExternalID != childID || strings.Join(tasks[0][0].AncestorExternalIDs, ",") != rootID+","+pageID {
		t.Fatalf("tasks %s", mustJSON(tasks))
	}
}

func TestNotionTaskWaitsForEveryPageBeforeFailing(t *testing.T) {
	f := newTaskFixture(t)
	failingID, slowID := uuid.NewString(), uuid.NewString()
	var slowSettled atomic.Bool
	r, integration := f.notionRunner(t, &fakeNotion{pages: func(id string) (*notion.PageContent, error) {
		if id == failingID {
			return nil, errors.New("Notion unavailable")
		}
		time.Sleep(50 * time.Millisecond)
		slowSettled.Store(true)
		return &notion.PageContent{PageInfo: notion.PageInfo{Title: "Page"}}, nil
	}})
	imp := f.notionImport(t, integration, map[string]any{})
	task := f.notionTask(t, imp, pageItem(failingID), pageItem(slowID))

	err := r.perform(context.Background(), f.app, task.Id)
	if err == nil || err.Error() != "Notion unavailable" {
		t.Fatalf("error %v", err)
	}
	if !slowSettled.Load() {
		t.Fatal("the task failed before every page settled")
	}
	if n := len(f.jobs.Named("NotionAPIImportTask")); n != 0 {
		t.Fatalf("scheduled %d", n)
	}
}

func TestNotionTaskStopsWhenTheImportHasFinished(t *testing.T) {
	f := newTaskFixture(t)
	fake := &fakeNotion{pages: pageWith(childPage(uuid.NewString()))}
	r, integration := f.notionRunner(t, fake)
	imp := f.notionImport(t, integration, map[string]any{"state": policy.ImportCompleted})
	task := f.notionTask(t, imp, pageItem(uuid.NewString()))

	if err := r.perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	if got := f.reload(t, task).GetString("state"); got != taskCanceled {
		t.Fatalf("task = %q", got)
	}
	if len(fake.fetched) != 0 || len(f.jobs.Named("NotionAPIImportTask")) != 0 {
		t.Fatalf("fetched %v", fake.fetched)
	}
}

// A deleted integration's token is not used: the task fails as
// Integration.findByPk with rejectOnEmpty does.
func TestNotionTaskFailsWhenTheIntegrationIsDeleted(t *testing.T) {
	f := newTaskFixture(t)
	fake := &fakeNotion{pages: pageWith()}
	r, integration := f.notionRunner(t, fake)
	imp := f.notionImport(t, integration, map[string]any{})
	task := f.notionTask(t, imp, pageItem(uuid.NewString()))
	testutil.Set(t, f.app, integration, "deletedAt", types.NowDateTime())

	if err := r.perform(context.Background(), f.app, task.Id); err == nil {
		t.Fatal("the task read Notion with a deleted integration")
	}
	if fake.token != "" || len(fake.fetched) != 0 {
		t.Fatalf("token %q, fetched %v", fake.token, fake.fetched)
	}
}

// A page is converted with its blocks, a database is an empty page with
// its pages as children, and what the integration cannot read is left
// out. Remote files become attachments, as Notion's links expire.
func TestNotionTaskReadsPagesAndDatabases(t *testing.T) {
	f := newTaskFixture(t)
	pageID, dbID, goneID, dbPageID, nestedID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fake := &fakeNotion{
		pages: func(id string) (*notion.PageContent, error) {
			if id == goneID {
				return nil, &notion.APIError{Status: 404, Code: notion.CodeObjectNotFound, Message: "Could not find page"}
			}
			return &notion.PageContent{
				PageInfo: notion.PageInfo{Title: "Page", Emoji: "📄", Author: "Ada", CreatedAt: &created},
				Blocks: []notion.Block{
					{"id": "b1", "type": "paragraph", "paragraph": map[string]any{"rich_text": []any{map[string]any{"plain_text": "Hello"}}}},
					{"id": "b2", "type": "image", "image": map[string]any{"type": "file", "file": map[string]any{"url": "https://s3.notion.test/a.png"}}},
					{"id": "b3", "type": "toggle", "has_children": true, "children": []notion.Block{childPage(nestedID)}},
				},
			}, nil
		},
		databases: func(string) (*notion.DatabaseContent, error) {
			return &notion.DatabaseContent{PageInfo: notion.PageInfo{Title: "Tasks"}, Pages: []notion.Page{{Type: notion.TypePage, ID: dbPageID, Name: "Task"}}}, nil
		},
	}
	r, integration := f.notionRunner(t, fake)
	imp := f.notionImport(t, integration, map[string]any{})
	dbItem := notionTaskItem{TaskItem: TaskItem{ExternalID: dbID}, Type: notion.TypeDatabase}
	task := f.notionTask(t, imp, pageItem(pageID), dbItem, pageItem(goneID))

	if err := r.perform(context.Background(), f.app, task.Id); err != nil {
		t.Fatal(err)
	}
	if fake.token != "notion-token" {
		t.Errorf("token %q", fake.token)
	}
	task = f.reload(t, task)
	var outputs []Output
	if err := json.Unmarshal(records.JSON(task, "output"), &outputs); err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 2 || task.GetString("state") != taskCompleted {
		t.Fatalf("outputs %s", records.JSON(task, "output"))
	}
	page, db := outputs[0], outputs[1]
	if page.ExternalID != pageID || page.Title != "Page" || page.Icon != "📄" || page.Author != "Ada" || !page.CreatedAt.Equal(created) {
		t.Errorf("page %+v", page)
	}
	if !strings.Contains(string(page.Content), "Hello") || !strings.Contains(string(page.Content), files.RedirectURL("")) || strings.Contains(string(page.Content), "s3.notion.test") {
		t.Errorf("page content %s", page.Content)
	}
	if db.ExternalID != dbID || db.Title != "Tasks" || string(db.Content) != string(content.Empty) {
		t.Errorf("database %+v", db)
	}
	if n := len(f.jobs.Named(uploadTask)); n != 1 {
		t.Errorf("uploads %d", n)
	}

	// The nested page and the database's page are the next tasks.
	var children []string
	for _, items := range f.createdTasks(t, imp) {
		for _, item := range items {
			children = append(children, item.ExternalID+":"+item.ParentExternalID+":"+item.RootExternalID)
		}
	}
	if strings.Join(children, " ") != nestedID+":"+pageID+":"+pageID+" "+dbPageID+":"+dbID+":"+dbID {
		t.Errorf("children %v", children)
	}
	if got := f.reload(t, imp).GetInt("documentCount"); got != 2 {
		t.Errorf("documentCount %d", got)
	}
}

// buildTasksInput: the workspace's top pages are the import's roots, with
// the permission the app sent.
func TestNotionImportStartsWithTheWorkspaceRoots(t *testing.T) {
	f := newTaskFixture(t)
	fake := &fakeNotion{roots: []notion.Page{{Type: notion.TypePage, ID: "p1", Name: "Root"}, {Type: notion.TypeDatabase, ID: "d1", Name: "Tasks"}}}
	r, integration := f.notionRunner(t, fake)
	imp := f.notionImport(t, integration, map[string]any{"state": policy.ImportCreated, "input": []any{map[string]any{"permission": "read"}}})

	if err := r.onCreation(context.Background(), f.app, imp.Id); err != nil {
		t.Fatal(err)
	}
	imp = f.reload(t, imp)
	want := `[{"externalId":"p1","permission":"read","type":"page"},{"externalId":"d1","permission":"read","type":"database"}]`
	if got := string(records.JSON(imp, "input")); got != want || imp.GetString("state") != policy.ImportInProgress {
		t.Fatalf("import %s %q", got, imp.GetString("state"))
	}
	tasks := f.createdTasks(t, imp)
	if len(tasks) != 1 || string(mustJSON(tasks[0])) != `[{"externalId":"p1","type":"page"},{"externalId":"d1","type":"database"}]` {
		t.Fatalf("tasks %s", mustJSON(tasks))
	}

	// A workspace with nothing shared has nothing to import.
	testutil.Set(t, f.app, imp, "state", policy.ImportCompleted)
	fake.roots = nil
	empty := f.notionImport(t, integration, map[string]any{"state": policy.ImportCreated, "input": []any{map[string]any{}}})
	if err := r.onCreation(context.Background(), f.app, empty.Id); err != nil {
		t.Fatal(err)
	}
	if empty = f.reload(t, empty); empty.GetString("state") != policy.ImportErrored || empty.GetString("error") != "Nothing to import" {
		t.Fatalf("empty import %q %q", empty.GetString("state"), empty.GetString("error"))
	}
}
