package revisions_test

import (
	"context"
	"math"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collab"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/revisions"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// queue records what the processors queue and publish.
type queue struct {
	mu        sync.Mutex
	enqueued  []events.Event
	delays    []time.Duration
	published []events.Event
}

func (q *queue) EnqueueWith(_ core.App, _ string, props any, opts jobs.Options) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.enqueued = append(q.enqueued, props.(events.Event))
	q.delays = append(q.delays, opts.Delay)
	return nil
}

func (q *queue) Publish(_ core.App, e events.Event) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.published = append(q.published, e)
	return nil
}

func (f *fixture) processors(q *queue) revisions.Processors {
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub, Events: f.pub}.WithDefaults(f.app)
	return revisions.Processors{Deps: deps, Queue: q, DebounceDelay: time.Minute}
}

func docEvent(name string, doc *core.Record, data map[string]any) events.Event {
	return events.Event{
		Name: name, DocumentID: doc.Id, CollectionID: doc.GetString("outlineCollectionId"), TeamID: doc.GetString("teamId"),
		ActorID: doc.GetString("createdById"), AuthType: "app", IP: "127.0.0.1", Data: data, CreatedAt: time.Now().UTC(),
	}
}

// commented is a paragraph of text with a comment mark on all of it.
func commented(text string) map[string]any {
	return map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "paragraph", "content": []any{map[string]any{
			"type": "text", "text": text,
			"marks": []any{map[string]any{"type": "comment", "attrs": map[string]any{"id": uuid.NewString(), "userId": uuid.NewString()}}},
		}}},
	}}
}

func (f *fixture) run(t *testing.T, ev events.Event) {
	t.Helper()
	if err := f.processors(&queue{}).Revisions(context.Background(), f.app, ev); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) pending(t *testing.T, doc *core.Record) []string {
	t.Helper()
	ids, err := collab.Collaborators(f.app, doc.Id, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func (f *fixture) track(t *testing.T, doc *core.Record, users ...*core.Record) int64 {
	t.Helper()
	var ids []string
	for _, u := range users {
		ids = append(ids, u.Id)
	}
	seq, err := collab.TrackCollaborators(f.app, doc.Id, ids)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// --- RevisionsProcessor (RevisionsProcessor.test.ts) ------------------------

func TestRevisionsProcessorCreatesRevision(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	f.run(t, docEvent("documents.update.debounced", doc, map[string]any{"done": true}))

	rev, err := revisions.FindLatest(f.app, doc.Id)
	if err != nil || rev == nil {
		t.Fatalf("expected a revision, got %v", err)
	}
	if rev.GetString("userId") != f.member.Id || rev.GetDateTime("createdAt").String() != doc.GetDateTime("updatedAt").String() ||
		rev.GetString("sourceMetadata") != `{"authType":"app"}` {
		t.Fatalf("unexpected revision %v", rev.PublicExport())
	}
	e := f.pub.events[len(f.pub.events)-1]
	if e.Name != "revisions.create" || e.ModelID != rev.Id || e.AuthType != "app" {
		t.Fatalf("unexpected event %+v", e)
	}
}

func TestRevisionsProcessorSkipsIdenticalRevision(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	f.revision(t, doc, f.member, nil)
	f.track(t, doc, f.viewer)

	f.run(t, docEvent("documents.update.debounced", doc, map[string]any{"done": true}))
	if n := f.count(t, dbx.HashExp{"documentId": doc.Id}); n != 1 {
		t.Fatalf("expected 1 revision, got %d", n)
	}

	// Without a cutoff, pending attribution is left alone.
	if got := f.pending(t, doc); !slices.Equal(got, []string{f.viewer.Id}) {
		t.Fatalf("unexpected pending collaborators %v", got)
	}
}

func TestRevisionsProcessorIgnoresCommentMarks(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	f.revision(t, doc, f.member, nil)

	f.save(t, doc, map[string]any{"content": commented("Hello world")})
	f.run(t, docEvent("documents.update.debounced", doc, map[string]any{"done": true}))
	if n := f.count(t, dbx.HashExp{"documentId": doc.Id}); n != 1 {
		t.Fatalf("expected no revision for comment marks, got %d", n)
	}

	f.save(t, doc, map[string]any{"content": commented("Hello there world")})
	f.run(t, docEvent("documents.update.debounced", doc, map[string]any{"done": true}))
	if n := f.count(t, dbx.HashExp{"documentId": doc.Id}); n != 2 {
		t.Fatalf("expected a revision for changed text, got %d", n)
	}
}

func TestRevisionsProcessorConsumesAttributionUpToCutoff(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	f.revision(t, doc, f.member, nil)
	included := f.track(t, doc, f.viewer)
	f.track(t, doc, f.admin)

	// Identical to the previous revision: the attribution is consumed.
	f.run(t, docEvent("documents.update", doc, map[string]any{"done": true, "collaborators": float64(included)}))
	if n := f.count(t, dbx.HashExp{"documentId": doc.Id}); n != 1 {
		t.Fatalf("expected 1 revision, got %d", n)
	}
	if got := f.pending(t, doc); !slices.Equal(got, []string{f.admin.Id}) {
		t.Fatalf("expected the later editor to stay pending, got %v", got)
	}
}

func TestRevisionsProcessorAttributesCollaborators(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	f.track(t, doc, f.viewer, f.admin)
	cutoff := f.track(t, doc, f.member)
	f.track(t, doc, f.viewer) // after the snapshot: stays pending

	f.run(t, docEvent("documents.update", doc, map[string]any{"done": true, "collaborators": float64(cutoff)}))
	rev, err := revisions.FindLatest(f.app, doc.Id)
	if err != nil || rev == nil {
		t.Fatalf("expected a revision, got %v", err)
	}
	if got := rev.GetStringSlice("collaboratorIds"); !slices.Equal(got, []string{f.admin.Id, f.member.Id}) {
		t.Fatalf("unexpected collaborators %v", got)
	}
	if got := f.pending(t, doc); !slices.Equal(got, []string{f.viewer.Id}) {
		t.Fatalf("expected the later edit to stay pending, got %v", got)
	}

	// The revision lists its collaborators, author first.
	data := f.as(t, f.member).Post("/api/revisions.info", map[string]any{"id": rev.Id}).Expect(t, http.StatusOK).Data()
	if n := len(data["collaborators"].([]any)); n != 2 {
		t.Fatalf("expected 2 collaborators, got %v", data["collaborators"])
	}
}

func TestRevisionsProcessorWaitsForLastConnection(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	f.run(t, docEvent("documents.update", doc, map[string]any{"done": false}))
	f.run(t, docEvent("documents.update", doc, nil))
	if n := f.count(t, dbx.HashExp{"documentId": doc.Id}); n != 0 {
		t.Fatalf("expected no revision while editing, got %d", n)
	}
	f.run(t, docEvent("documents.publish", doc, nil))
	if n := f.count(t, dbx.HashExp{"documentId": doc.Id}); n != 1 {
		t.Fatalf("expected a revision on publish, got %d", n)
	}
}

func TestRevisionsProcessorSkipsIdenticalRevisionWithoutContent(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	f.save(t, doc, map[string]any{"content": nil, "text": "Hello world"})

	// The revision has no content, and no text either.
	f.run(t, docEvent("documents.publish", doc, nil))
	f.run(t, docEvent("documents.update.debounced", doc, map[string]any{"done": true}))
	if n := f.count(t, dbx.HashExp{"documentId": doc.Id}); n != 1 {
		t.Fatalf("expected 1 revision, got %d", n)
	}
}

// racing runs before its first Markdown parse, as another job could between
// the processor's comparison and its transaction.
type racing struct {
	*content.Stub
	before func()
}

func (r *racing) MarkdownToProsemirror(ctx context.Context, markdown string) (content.Data, error) {
	if before := r.before; before != nil {
		r.before = nil
		before()
	}
	return r.Stub.MarkdownToProsemirror(ctx, markdown)
}

func TestRevisionsProcessorDoesNotDuplicateARacingRevision(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)

	// An older revision with Markdown text only, which the comparison parses.
	old := f.revision(t, doc, f.member, nil)
	f.save(t, old, map[string]any{"content": nil, "text": "Old", "createdAt": doc.GetDateTime("updatedAt").Time().Add(-time.Hour)})

	// Another job makes the same revision while this one compares.
	stub := &content.Stub{}
	conv := &racing{Stub: stub, before: func() { f.revision(t, doc, f.member, nil) }}
	deps := service.Deps{Content: conv, Collab: stub, Events: f.pub}.WithDefaults(f.app)
	p := revisions.Processors{Deps: deps, Queue: &queue{}, DebounceDelay: time.Minute}
	if err := p.Revisions(context.Background(), f.app, docEvent("documents.update.debounced", doc, map[string]any{"done": true})); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, dbx.HashExp{"documentId": doc.Id}); n != 2 {
		t.Fatalf("expected the racing revision only, got %d revisions", n)
	}
}

// --- DebounceProcessor ------------------------------------------------------

func TestDebounceProcessor(t *testing.T) {
	f := setup(t)
	doc := f.doc(t, f.open, f.member)
	q := &queue{}
	p := f.processors(q)
	ctx := context.Background()

	// An update comes back delayed.
	if err := p.Debounce(ctx, f.app, docEvent("documents.update", doc, nil)); err != nil {
		t.Fatal(err)
	}
	if len(q.enqueued) != 1 || q.enqueued[0].Name != "documents.update.delayed" || q.delays[0] != time.Minute {
		t.Fatalf("unexpected delayed events %+v %v", q.enqueued, q.delays)
	}

	// A delayed event older than the last edit is dropped.
	stale := q.enqueued[0]
	stale.CreatedAt = doc.GetDateTime("updatedAt").Time().Add(-time.Second)
	if err := p.Debounce(ctx, f.app, stale); err != nil {
		t.Fatal(err)
	}
	if len(q.published) != 0 {
		t.Fatalf("expected nothing published, got %+v", q.published)
	}

	// The last edit's delayed event goes on as debounced.
	if err := p.Debounce(ctx, f.app, q.enqueued[0]); err != nil {
		t.Fatal(err)
	}
	if len(q.published) != 1 || q.published[0].Name != "documents.update.debounced" || q.published[0].DocumentID != doc.Id {
		t.Fatalf("unexpected published events %+v", q.published)
	}

	// Nothing for a deleted document, even for the delayed event of its last
	// edit: the deletion's save is that edit, so only deletedAt drops it.
	f.save(t, doc, map[string]any{"deletedAt": types.NowDateTime()})
	last := q.enqueued[0]
	last.CreatedAt = doc.GetDateTime("updatedAt").Time()
	if err := p.Debounce(ctx, f.app, last); err != nil || len(q.published) != 1 {
		t.Fatalf("expected nothing more published, got %+v %v", q.published, err)
	}
}
