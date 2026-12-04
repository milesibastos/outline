package collab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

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
// converting, when set, runs while the state converts.
type historyConverter struct {
	content.Stub
	converting func()
}

func (c *historyConverter) StateToProsemirror(ctx context.Context, state string) (content.Data, error) {
	if c.converting != nil {
		c.converting()
	}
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
	s.open([]string{e.doc.Id}, time.Now())
	if e.flatten(time.Now()) {
		t.Fatal("state was replaced while a session is open")
	}

	// Not until the sidecar had time to store the room once the last
	// session closed.
	s.close(e.app, e.doc.Id, time.Now())
	if e.flatten(time.Now()) {
		t.Fatal("state was replaced right after the last session closed")
	}
	s.close(e.app, e.doc.Id, time.Now().Add(-closeGrace))
	if !e.flatten(time.Now()) {
		t.Fatal("state was not replaced after the sessions closed")
	}
}

// A sidecar that stopped refreshing its records has no open sessions.
func TestCollaborationSessionsExpire(t *testing.T) {
	app := testutil.App(t)
	s := sessionsOf(app)
	s.open([]string{"abc"}, time.Now().Add(-sessionTTL+time.Minute))
	if !SessionExists(app, "abc") {
		t.Fatal("expected a session of abc")
	}
	s.open([]string{"abc"}, time.Now().Add(-sessionTTL))
	if SessionExists(app, "abc") {
		t.Fatal("the session did not expire")
	}
}

// The sidecar's reports record sessions, and a closed one counts for
// closeGrace only. Unlike TestSessionsAreRecordedByTheSidecar, the server
// has not started serving, so no reconnect window hides the records.
func TestRecordSessions(t *testing.T) {
	app := testutil.App(t)
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	r.POST("/collaboration.sessions", (&handlers{}).recordSessions)
	mux, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	post := func(body string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/collaboration.sessions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	if status := post(`{"documentIds":["abc"]}`); status != http.StatusBadRequest {
		t.Fatalf("without open: status %d", status)
	}
	if SessionExists(app, "abc") {
		t.Fatal("a request without open recorded a session")
	}
	if status := post(`{"documentIds":["abc","def"],"open":true}`); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if !SessionExists(app, "abc") || !SessionExists(app, "def") || SessionExists(app, "other") {
		t.Fatal("expected sessions of abc and def only")
	}

	post(`{"documentIds":["abc"],"open":false}`)
	s := sessionsOf(app)
	s.mu.Lock()
	expires := s.expires["abc"]
	s.mu.Unlock()
	if !SessionExists(app, "abc") || expires.After(time.Now().Add(closeGrace)) {
		t.Fatalf("the closed session expires at %v, want within closeGrace", expires)
	}
}

func TestFlattenWaitsForClientsToReconnectAfterStart(t *testing.T) {
	e := newFlattenEnv(t, buildState("Hello", 1_100_000))
	s := sessionsOf(e.app)

	// Clients connected to the previous process have not connected again.
	s.serving(time.Now())
	if e.flatten(time.Now()) {
		t.Fatal("state was replaced while clients may be reconnecting")
	}

	s.serving(time.Now().Add(-reconnectGrace))
	if !e.flatten(time.Now()) {
		t.Fatal("state was not replaced after clients had time to reconnect")
	}
}

func TestServingStartsBeforeEarlierServeHooks(t *testing.T) {
	app := testutil.App(t)

	// Like the job queue, which is registered first and starts on serve.
	var reconnecting bool
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		reconnecting = SessionExists(se.App, "abc")
		return se.Next()
	})
	Register(app, Config{})
	testutil.Handler(t, app)
	if !reconnecting {
		t.Error("jobs could run before the server counts documents as open")
	}
}

func TestFlattenKeepsStateChangedDuringConversion(t *testing.T) {
	e := newFlattenEnv(t, buildState("Hello", 1_100_000))
	changed := buildState("Hello again", 1_100_000)
	e.conv.converting = func() {
		doc := e.reload()
		doc.Set("state", changed)
		if err := e.app.SaveNoValidate(doc); err != nil {
			t.Fatal(err)
		}
	}

	if e.flatten(time.Now().Add(time.Hour)) {
		t.Fatal("state was replaced")
	}
	if got := e.reload().GetString("state"); got != changed {
		t.Error("the new state was overwritten")
	}
}

func TestFlattenKeepsStateChangedSilentlyDuringConversion(t *testing.T) {
	e := newFlattenEnv(t, buildState("Hello", 1_100_000))
	changed := buildState("Hello again", 1_100_000)
	e.conv.converting = func() {
		// Like anchoring a comment: the state changes, while updatedAt and
		// the generation stay.
		if _, err := e.app.DB().Update("documents", dbx.Params{"state": changed}, dbx.HashExp{"id": e.doc.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
	}

	if e.flatten(time.Now().Add(time.Hour)) {
		t.Fatal("state was replaced")
	}
	if got := e.reload().GetString("state"); got != changed {
		t.Error("the new state was overwritten")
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

type scheduled struct {
	props FlattenProps
	opts  jobs.Options
}

func TestDocumentStateProcessor(t *testing.T) {
	e := newFlattenEnv(t, buildState("Hello", 1_100_000))

	// The debounced update flattens state that has not changed since.
	debounced := events.Event{Name: "documents.update.debounced", DocumentID: e.doc.Id, CreatedAt: time.Now()}
	if err := e.f.process(context.Background(), e.app, debounced); err != nil {
		t.Fatal(err)
	}
	if got := e.reload().GetInt("stateGeneration"); got != 1 {
		t.Errorf("stateGeneration = %d, want 1", got)
	}
}

func TestLastSessionSchedulesFlattening(t *testing.T) {
	small := newFlattenEnv(t, buildState("Hello", 10))
	large := newFlattenEnv(t, buildState("Hello", 1_100_000))
	var queued []scheduled
	for _, e := range []*flattenEnv{small, large} {
		e.f.schedule = func(_ core.App, props FlattenProps, opts jobs.Options) error {
			queued = append(queued, scheduled{props, opts})
			return nil
		}
		s := sessionsOf(e.app)
		s.onClosed(e.f.closed)
		s.open([]string{e.doc.Id}, time.Now())
		if len(queued) != 0 {
			t.Fatalf("scheduled %v while a session is open", queued)
		}
		s.close(e.app, e.doc.Id, time.Now())
	}

	// Small state is not worth a job.
	want := scheduled{FlattenProps{DocumentID: large.doc.Id},
		jobs.Options{Delay: time.Minute, Key: "flatten-document-state:" + large.doc.Id}}
	if len(queued) != 1 || queued[0] != want {
		t.Fatalf("scheduled %v, want %v", queued, want)
	}
}
