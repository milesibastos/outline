package collab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// historyConverter is content.Stub, whose state is base64 of the content
// JSON, reading state as compact JSON: whitespace in the state stands for
// edit history that the content does not keep.
type historyConverter struct{ content.Stub }

func (c *historyConverter) StateToProsemirror(ctx context.Context, state string) (content.Data, error) {
	raw, err := c.Stub.StateToProsemirror(ctx, state)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	err = json.Compact(&b, raw)
	return b.Bytes(), err
}

// buildState is state with the given text and length of history.
func buildState(text string, history int) string {
	doc, _ := json.Marshal(map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}},
	}})
	return base64.StdEncoding.EncodeToString(append(doc, strings.Repeat(" ", history)...))
}

type flattenEnv struct {
	t    *testing.T
	app  core.App
	conv *historyConverter
	f    flattener
	doc  *core.Record
}

func newFlattenEnv(t *testing.T, state string) *flattenEnv {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "ana@acme.test", "admin")
	doc := testutil.Save(t, app, "documents", map[string]any{
		"title": "Doc", "urlId": urls.NewURLID(), "teamId": team.Id,
		"createdById": user.Id, "lastModifiedById": user.Id, "text": "Hello",
	})
	// Without hooks and leaving updatedAt, as the Node test's setState.
	if _, err := app.DB().Update("documents", dbx.Params{"state": state}, dbx.HashExp{"id": doc.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	conv := &historyConverter{}
	return &flattenEnv{t: t, app: app, conv: conv, doc: doc,
		f: flattener{deps: service.Deps{Content: conv, Collab: conv}}}
}

func (e *flattenEnv) flatten(since time.Time) bool {
	e.t.Helper()
	ok, err := e.f.flatten(context.Background(), e.app, e.doc.Id, since)
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func (e *flattenEnv) reload() *core.Record {
	e.t.Helper()
	rec, err := e.app.FindRecordById("documents", e.doc.Id)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

func TestFlattenReplacesLargeStateThatIsMostlyHistory(t *testing.T) {
	e := newFlattenEnv(t, buildState("Hello", 1_100_000))

	if !e.flatten(time.Now()) {
		t.Fatal("state was not replaced")
	}
	doc := e.reload()
	if got := doc.GetInt("stateGeneration"); got != 1 {
		t.Errorf("stateGeneration = %d, want 1", got)
	}
	if n := stateBytes(doc.GetString("state")); n >= 1000 {
		t.Errorf("state is %d bytes, want less than 1000", n)
	}
	data, _ := e.conv.StateToProsemirror(context.Background(), doc.GetString("state"))
	if !bytes.Contains(data, []byte("Hello")) {
		t.Errorf("state lost the content: %s", data)
	}
	// Silent, like the Node update.
	if doc.GetDateTime("updatedAt").String() != e.doc.GetDateTime("updatedAt").String() {
		t.Error("updatedAt changed")
	}
	if len(e.conv.Reloaded) != 1 || e.conv.Reloaded[0] != e.doc.Id {
		t.Errorf("reloaded %v, want the document", e.conv.Reloaded)
	}
}

func TestFlattenSkipsDocumentUpdatedAfterSince(t *testing.T) {
	e := newFlattenEnv(t, buildState("Hello", 1_100_000))

	if e.flatten(e.doc.GetDateTime("updatedAt").Time().Add(-time.Second)) {
		t.Fatal("state was replaced")
	}
	if got := e.reload().GetInt("stateGeneration"); got != 0 {
		t.Errorf("stateGeneration = %d, want 0", got)
	}
	if len(e.conv.Reloaded) != 0 {
		t.Errorf("reloaded %v", e.conv.Reloaded)
	}
}

func TestFlattenWaitsForCollaborationSessions(t *testing.T) {
	e := newFlattenEnv(t, buildState("Hello", 1_100_000))
	s := sessionsOf(e.app)
	s.open(e.doc.Id)
	s.open(e.doc.Id)

	if e.flatten(time.Now()) {
		t.Fatal("state was replaced while a session is open")
	}
	s.close(e.doc.Id)
	if e.flatten(time.Now()) {
		t.Fatal("state was replaced while a session is open")
	}
	// Once the last session closes.
	s.close(e.doc.Id)
	if !e.flatten(time.Now()) {
		t.Fatal("state was not replaced after the sessions closed")
	}
}

func TestFlattenKeepsStateThatIsMostlyContent(t *testing.T) {
	e := newFlattenEnv(t, buildState(strings.Repeat("y", 1_100_000), 0))

	if e.flatten(time.Now()) {
		t.Fatal("state was replaced")
	}
	if got := e.reload().GetInt("stateGeneration"); got != 0 {
		t.Errorf("stateGeneration = %d, want 0", got)
	}
}

func TestFlattenKeepsSmallState(t *testing.T) {
	e := newFlattenEnv(t, buildState("Hello", 10))

	if e.flatten(time.Now()) {
		t.Fatal("state was replaced")
	}
}

type enqueued struct {
	name  string
	props any
	opts  jobs.Options
}

type fakeQueue struct{ jobs []enqueued }

func (q *fakeQueue) EnqueueWith(_ core.App, name string, props any, opts jobs.Options) error {
	q.jobs = append(q.jobs, enqueued{name, props, opts})
	return nil
}

func TestDocumentStateProcessor(t *testing.T) {
	e := newFlattenEnv(t, buildState("Hello", 1_100_000))
	q := &fakeQueue{}
	e.f.queue = q
	ctx := context.Background()
	update := func(data map[string]any) events.Event {
		return events.Event{Name: "documents.update", DocumentID: e.doc.Id, CreatedAt: time.Now(), Data: data}
	}

	// API updates and saves while editors stay connected schedule nothing.
	for _, ev := range []events.Event{
		update(nil),
		update(map[string]any{"multiplayer": true, "done": false}),
	} {
		if err := e.f.process(ctx, e.app, ev); err != nil {
			t.Fatal(err)
		}
	}
	if len(q.jobs) != 0 {
		t.Fatalf("queued %v", q.jobs)
	}

	// The save after the last connection left schedules the task.
	if err := e.f.process(ctx, e.app, update(map[string]any{"multiplayer": true, "done": true})); err != nil {
		t.Fatal(err)
	}
	want := enqueued{flattenDocumentStateTask, FlattenProps{DocumentID: e.doc.Id},
		jobs.Options{Delay: time.Minute, Key: "flatten-document-state:" + e.doc.Id}}
	if len(q.jobs) != 1 || q.jobs[0] != want {
		t.Fatalf("queued %v, want %v", q.jobs, want)
	}

	// The debounced update flattens state that has not changed since.
	debounced := events.Event{Name: "documents.update.debounced", DocumentID: e.doc.Id, CreatedAt: time.Now()}
	if err := e.f.process(ctx, e.app, debounced); err != nil {
		t.Fatal(err)
	}
	if got := e.reload().GetInt("stateGeneration"); got != 1 {
		t.Errorf("stateGeneration = %d, want 1", got)
	}
}
