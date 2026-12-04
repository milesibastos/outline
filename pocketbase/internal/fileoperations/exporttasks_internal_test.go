package fileoperations

// These tests port server/queues/tasks/ExportTask.test.ts. As there, the
// export's data comes from a stub writer.

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type exportFixture struct {
	app    core.App
	deps   service.Deps
	events *testutil.Events
	team   *core.Record
	user   *core.Record
}

func newExportFixture(t *testing.T) *exportFixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	f := &exportFixture{app: app, events: &testutil.Events{}}
	cfg := files.Config{SecretKey: "secret", URL: "https://outline.test", KeyPrefix: "outline"}
	f.deps = service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}, Events: f.events, Files: &cfg}.WithDefaults(app)
	f.team = testutil.Team(t, app, "Acme")
	f.user = testutil.User(t, app, f.team, "ana@acme.test", "admin")
	return f
}

// writeData is a writer whose export is "data", as exportToTempFile.
func writeData(_ context.Context, _ core.App, _, _ *core.Record, w io.Writer) error {
	_, err := io.WriteString(w, "data")
	return err
}

// save saves a new export with extra columns, as buildFileOperation does.
func (f *exportFixture) save(t *testing.T, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{
		"type": "export", "state": "creating", "format": "outline-markdown",
		"key": "uploads/" + f.team.Id + "/export.zip", "userId": f.user.Id, "teamId": f.team.Id,
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, collectionName, data)
}

// fresh reads the file operation again.
func (f *exportFixture) fresh(t *testing.T, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collectionName, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// perform runs ExportTask for a new export with extra columns.
func (f *exportFixture) perform(t *testing.T, write ExportWriter, extra map[string]any) (*core.Record, error) {
	t.Helper()
	return f.performContext(t, context.Background(), write, extra)
}

// performContext is perform with the job's context.
func (f *exportFixture) performContext(t *testing.T, ctx context.Context, write ExportWriter, extra map[string]any) (*core.Record, error) {
	t.Helper()
	op := f.save(t, extra)
	err := (&exporter{deps: f.deps, write: write}).perform(ctx, f.app, op.Id)
	return f.fresh(t, op.Id), err
}

func (f *exportFixture) notifications(t *testing.T) []*core.Record {
	t.Helper()
	recs, err := f.app.FindAllRecords("notifications", dbx.HashExp{"userId": f.user.Id})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func TestExportTaskNotifiesOnCompletion(t *testing.T) {
	f := newExportFixture(t)

	// should notify the user in the app when the export completes
	op, err := f.perform(t, writeData, nil)
	if err != nil {
		t.Fatal(err)
	}
	notifications := f.notifications(t)
	if len(notifications) != 1 || notifications[0].GetString("event") != exportCompleted || notifications[0].GetString("fileOperationId") != op.Id {
		t.Fatalf("unexpected notifications %v", notifications)
	}
	if op.GetString("state") != "complete" || op.GetString("url") != files.URLForKey(op.GetString("key")) || op.GetInt("size") != 4 {
		t.Fatalf("unexpected file operation %v", op.PublicExport())
	}
	if data, err := f.deps.Storage.Read(op.GetString("key")); err != nil || string(data) != "data" {
		t.Fatalf("the export was not stored: %q %v", data, err)
	}

	// Each state change is sent to the client, and the notification is
	// created with its event.
	var states []any
	for _, ev := range f.events.Named("fileOperations.update") {
		states = append(states, ev.Data["state"])
		if ev.ModelID != op.Id || ev.ActorID != f.user.Id || ev.TeamID != f.team.Id || ev.Data["id"] != op.Id {
			t.Fatalf("unexpected event %+v", ev)
		}
	}
	if !slices.Equal(states, []any{"creating", "uploading", "complete"}) {
		t.Fatalf("unexpected states %v", states)
	}
	if evs := f.events.Named("notifications.create"); len(evs) != 1 || evs[0].ModelID != notifications[0].Id || evs[0].UserID != f.user.Id {
		t.Fatalf("unexpected notification events %+v", evs)
	}
}

func TestExportTaskNotifiesOnFailure(t *testing.T) {
	f := newExportFixture(t)
	fail := func(context.Context, core.App, *core.Record, *core.Record, io.Writer) error {
		return errors.New("Export failed")
	}

	// should notify the user in the app when the export fails
	op, err := f.perform(t, fail, nil)
	if err == nil || err.Error() != "Export failed" {
		t.Fatalf("unexpected error %v", err)
	}
	notifications := f.notifications(t)
	if len(notifications) != 1 || notifications[0].GetString("fileOperationId") != op.Id {
		t.Fatalf("unexpected notifications %v", notifications)
	}
	if op.GetString("state") != "error" || op.GetString("error") != "Export failed" {
		t.Fatalf("unexpected file operation %v", op.PublicExport())
	}

	// The error is cut as lodash's truncate cuts it.
	long := func(context.Context, core.App, *core.Record, *core.Record, io.Writer) error {
		return errors.New(strings.Repeat("a", 300))
	}
	if op, _ = f.perform(t, long, nil); op.GetString("error") != strings.Repeat("a", 252)+"..." {
		t.Fatalf("unexpected error %q", op.GetString("error"))
	}
}

func TestExportTaskNotificationSource(t *testing.T) {
	f := newExportFixture(t)
	c := testutil.Save(t, f.app, "collections", map[string]any{"name": "Private", "urlId": "col0000001", "teamId": f.team.Id, "createdById": f.user.Id})

	// The notification keeps its source, so that it can be revoked when the
	// user can no longer read it. RevokeUserNotificationsTask, which the
	// Node test runs next, is not ported yet.
	if _, err := f.perform(t, writeData, map[string]any{"outlineCollectionId": c.Id}); err != nil {
		t.Fatal(err)
	}
	if n := f.notifications(t); len(n) != 1 || n[0].GetString("outlineCollectionId") != c.Id {
		t.Fatalf("unexpected notifications %v", n)
	}
}

func TestExportTaskUnsubscribed(t *testing.T) {
	f := newExportFixture(t)
	f.user.Set("notificationSettings", map[string]any{exportCompleted: false})
	if err := f.app.Save(f.user); err != nil {
		t.Fatal(err)
	}

	// should not notify a user that is not subscribed
	if _, err := f.perform(t, writeData, nil); err != nil {
		t.Fatal(err)
	}
	if n := f.notifications(t); len(n) != 0 {
		t.Fatalf("unexpected notifications %v", n)
	}
}

func TestExportTaskKeepsDelete(t *testing.T) {
	f := newExportFixture(t)

	// The task's updates do not undo a delete made while the export runs,
	// as Sequelize's update writes only the changed columns.
	deleteDuring := func(ctx context.Context, app core.App, op, user *core.Record, w io.Writer) error {
		rec, err := app.FindRecordById(collectionName, op.Id)
		if err != nil {
			return err
		}
		rec.Set("deletedAt", types.NowDateTime())
		if err := app.Save(rec); err != nil {
			return err
		}
		return writeData(ctx, app, op, user, w)
	}
	op, err := f.perform(t, deleteDuring, nil)
	if err != nil {
		t.Fatal(err)
	}
	if op.GetString("deletedAt") == "" || op.GetString("state") != "complete" {
		t.Fatalf("unexpected file operation %v", op.PublicExport())
	}
}

func TestExportTaskCancelled(t *testing.T) {
	f := newExportFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	stop := func(ctx context.Context, _ core.App, _, _ *core.Record, _ io.Writer) error {
		cancel()
		return ctx.Err()
	}

	// A job cancelled as the server stops runs again on the next start, so
	// the export is neither failed nor notified.
	op, err := f.performContext(t, ctx, stop, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected error %v", err)
	}
	if op.GetString("state") != "creating" || op.GetString("error") != "" {
		t.Fatalf("unexpected file operation %v", op.PublicExport())
	}
	if n := f.notifications(t); len(n) != 0 {
		t.Fatalf("unexpected notifications %v", n)
	}
}

func TestExportTaskOnFailed(t *testing.T) {
	f := newExportFixture(t)
	e := &exporter{deps: f.deps, write: writeData}

	// A job that failed before perform finished, as after the server
	// stopped during its only attempt, fails its export. A panic's stack
	// is not kept.
	op := f.save(t, nil)
	e.onFailed(f.app, op.Id, errors.New("no attempts left\ngoroutine 1 [running]:"))
	if fresh := f.fresh(t, op.Id); fresh.GetString("state") != "error" || fresh.GetString("error") != "no attempts left" {
		t.Fatalf("unexpected file operation %v", fresh.PublicExport())
	}
	if n := f.notifications(t); len(n) != 1 {
		t.Fatalf("unexpected notifications %v", n)
	}

	// An export that perform finished is left as it is.
	e.onFailed(f.app, op.Id, errors.New("again"))
	if fresh := f.fresh(t, op.Id); fresh.GetString("error") != "no attempts left" {
		t.Fatalf("unexpected file operation %v", fresh.PublicExport())
	}
	if n := f.notifications(t); len(n) != 1 {
		t.Fatalf("unexpected notifications %v", n)
	}
}
