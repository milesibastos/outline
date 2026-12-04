package repo_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
	"github.com/milesibastos/outline/pocketbase/records"
)

// published collects the events the publisher received.
type published struct {
	mu     sync.Mutex
	events []events.Event
}

func (p *published) Publish(app core.App, e events.Event) error {
	events.AfterCommit(app, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.events = append(p.events, e)
	})
	return nil
}

func (p *published) names() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]int{}
	for _, e := range p.events {
		out[e.Name]++
	}
	return out
}

type fixture struct {
	app   core.App
	store *repo.Store
	pub   *published
	team  *core.Record
	users []*core.Record
	coll  *core.Record
	docs  []*core.Record
}

func setup(t testing.TB, users, docs int) *fixture {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	records.Register(app)

	pub := &published{}
	repo.RegisterHooks(app, pub)
	f := &fixture{app: app, store: repo.New(app), pub: pub}
	f.team = save(t, app, "teams", map[string]any{"name": "Acme"})
	for i := 0; i < users; i++ {
		f.users = append(f.users, save(t, app, "users", map[string]any{
			"name": fmt.Sprintf("User %d", i), "email": fmt.Sprintf("u%d@example.com", i), "teamId": f.team.Id,
		}))
	}
	f.coll = save(t, app, "collections", map[string]any{
		"name": "Engineering", "teamId": f.team.Id, "createdById": f.users[0].Id,
	})
	for i := 0; i < docs; i++ {
		f.docs = append(f.docs, save(t, app, "documents", map[string]any{
			"title": fmt.Sprintf("Doc %d", i), "urlId": fmt.Sprintf("doc%07d", i), "teamId": f.team.Id, "outlineCollectionId": f.coll.Id,
			"createdById": f.users[0].Id, "lastModifiedById": f.users[0].Id,
		}))
	}
	return f
}

func (f *fixture) as(i int) context.Context {
	return reqctx.WithActor(context.Background(), reqctx.Actor{
		UserID: f.users[i].Id, TeamID: f.team.Id, AuthType: "app", IP: "127.0.0.1",
	})
}

func save(t testing.TB, app core.App, collection string, data map[string]any) *core.Record {
	t.Helper()
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(c)
	r.Load(data)
	if err := app.Save(r); err != nil {
		t.Fatalf("save %s: %v", collection, err)
	}
	return r
}

func storedEvents(t *testing.T, app core.App, name string) []*core.Record {
	t.Helper()
	recs, err := app.FindRecordsByFilter(events.Collection, "name = {:n}", "createdAt", 0, 0, dbx.Params{"n": name})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func count(t *testing.T, app core.App, collection string) int {
	t.Helper()
	n, err := app.CountRecords(collection)
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func TestStarLifecycleWritesEvents(t *testing.T) {
	f := setup(t, 2, 2)
	ctx := f.as(0)

	star, err := f.store.CreateStar(ctx, f.docs[0].Id, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if star.Index == "" {
		t.Fatal("expected an index")
	}
	second, err := f.store.CreateStar(ctx, f.docs[1].Id, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !(second.Index < star.Index) {
		t.Fatalf("expected the new star first: %q, %q", second.Index, star.Index)
	}

	// starring the same document again returns the star and writes nothing
	again, err := f.store.CreateStar(ctx, f.docs[0].Id, "", "")
	if err != nil || again.ID != star.ID {
		t.Fatalf("expected the same star, got %v, %v", again, err)
	}

	created := storedEvents(t, f.app, "stars.create")
	if len(created) != 2 {
		t.Fatalf("expected 2 stars.create events, got %d", len(created))
	}
	ev := created[0]
	for field, want := range map[string]string{
		"modelId": star.ID, "actorId": f.users[0].Id, "userId": f.users[0].Id,
		"teamId": f.team.Id, "documentId": f.docs[0].Id, "ip": "127.0.0.1", "authType": "app",
	} {
		if got := ev.GetString(field); got != want {
			t.Errorf("event %s = %q, want %q", field, got, want)
		}
	}
	var changes events.Changes
	if err := ev.UnmarshalJSONField("changes", &changes); err != nil || changes.Attributes["index"] != star.Index {
		t.Errorf("unexpected create changes %+v (%v)", changes, err)
	}

	// another user may not move it, and nothing is written
	if _, err := f.store.UpdateStar(f.as(1), star.ID, "a"); !errors.Is(err, repo.ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
	moved, err := f.store.UpdateStar(ctx, star.ID, "a")
	if err != nil || moved.Index != "a" {
		t.Fatalf("update: %v, %v", moved, err)
	}
	updated := storedEvents(t, f.app, "stars.update")
	if len(updated) != 1 {
		t.Fatalf("expected 1 stars.update event, got %d", len(updated))
	}
	changes = events.Changes{}
	_ = updated[0].UnmarshalJSONField("changes", &changes)
	if changes.Attributes["index"] != "a" || changes.Previous["index"] != star.Index || len(changes.Attributes) != 1 {
		t.Errorf("unexpected update changes %+v", changes)
	}

	if err := f.store.DeleteStar(ctx, star.ID); err != nil {
		t.Fatal(err)
	}
	if len(storedEvents(t, f.app, "stars.delete")) != 1 {
		t.Fatal("expected a stars.delete event")
	}
	got := f.pub.names()
	if got["stars.create"] != 2 || got["stars.update"] != 1 || got["stars.delete"] != 1 {
		t.Fatalf("unexpected published events %v", got)
	}
}

// A failure anywhere in the transaction undoes the change and its event, and
// nothing is published.
func TestRollbackDiscardsChangeEventAndPublish(t *testing.T) {
	f := setup(t, 1, 1)
	boom := errors.New("boom")
	err := f.store.InTx(func(tx *repo.Store) error {
		if _, err := tx.CreateStar(f.as(0), f.docs[0].Id, "", ""); err != nil {
			return err
		}
		if n := count(t, tx.App(), "stars"); n != 1 {
			t.Errorf("expected the star inside the transaction, got %d", n)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom, got %v", err)
	}
	if n := count(t, f.app, "stars"); n != 0 {
		t.Fatalf("expected no stars, got %d", n)
	}
	if n := count(t, f.app, "events"); n != 0 {
		t.Fatalf("expected no events, got %d", n)
	}
	if len(f.pub.names()) != 0 {
		t.Fatalf("expected nothing published, got %v", f.pub.names())
	}
}

// Outline's findOrCreateWithCtx can create duplicates here, as Postgres has
// no unique index on stars. Inside one write transaction it cannot.
func TestConcurrentStarCreatesOneStar(t *testing.T) {
	f := setup(t, 1, 1)
	const n = 30
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, err := f.store.CreateStar(f.as(0), f.docs[0].Id, "", "")
			errs[i] = err
			if s != nil {
				ids[i] = s.ID
			}
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if ids[i] != ids[0] {
			t.Fatalf("expected one star, got %s and %s", ids[0], ids[i])
		}
	}
	if c := count(t, f.app, "stars"); c != 1 {
		t.Fatalf("expected 1 star, got %d", c)
	}
	if c := len(storedEvents(t, f.app, "stars.create")); c != 1 {
		t.Fatalf("expected 1 event, got %d", c)
	}
}

// Pin's limit needs pg_advisory_xact_lock in Postgres. Here 12 concurrent
// requests for 12 documents must leave exactly PinMax pins.
func TestPinLimitHoldsUnderConcurrency(t *testing.T) {
	f := setup(t, 1, 12)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, limited := 0, 0
	for _, doc := range f.docs {
		wg.Add(1)
		go func(docID string) {
			defer wg.Done()
			_, err := f.store.CreatePin(f.as(0), docID, "", "")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, repo.ErrPinLimit):
				limited++
			default:
				t.Error(err)
			}
		}(doc.Id)
	}
	wg.Wait()
	if ok != repo.PinMax || limited != len(f.docs)-repo.PinMax {
		t.Fatalf("expected %d pins and %d refusals, got %d and %d", repo.PinMax, len(f.docs)-repo.PinMax, ok, limited)
	}
	if c := count(t, f.app, "pins"); c != repo.PinMax {
		t.Fatalf("expected %d pins, got %d", repo.PinMax, c)
	}
	if c := len(storedEvents(t, f.app, "pins.create")); c != repo.PinMax {
		t.Fatalf("expected %d events, got %d", repo.PinMax, c)
	}

	// pins come back in index order, each after the previous
	pins, err := f.store.Pins().List(context.Background(), f.team.Id, "", repo.Page{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(pins); i++ {
		if !(pins[i-1].Index < pins[i].Index) {
			t.Fatalf("pins out of order: %q, %q", pins[i-1].Index, pins[i].Index)
		}
	}

	// a collection is a separate destination
	if _, err := f.store.CreatePin(f.as(0), f.docs[0].Id, f.coll.Id, ""); err != nil {
		t.Fatal(err)
	}
}

// Writes that bypass the Store, like the REST API or the dashboard, still run
// their hooks in a transaction, so the limit holds; they write no events.
func TestPinLimitHoldsWithoutStore(t *testing.T) {
	f := setup(t, 1, 12)
	var wg sync.WaitGroup
	for _, doc := range f.docs {
		wg.Add(1)
		go func(docID string) {
			defer wg.Done()
			c, _ := f.app.FindCachedCollectionByNameOrId("pins")
			r := core.NewRecord(c)
			r.Load(map[string]any{"documentId": docID, "teamId": f.team.Id, "createdById": f.users[0].Id})
			_ = f.app.Save(r)
		}(doc.Id)
	}
	wg.Wait()
	if c := count(t, f.app, "pins"); c != repo.PinMax {
		t.Fatalf("expected %d pins, got %d", repo.PinMax, c)
	}
	if c := count(t, f.app, "events"); c != 0 {
		t.Fatalf("expected no events, got %d", c)
	}
}

// Reaction's hooks read the comment with NO_KEY_UPDATE in Postgres so that
// concurrent reactions do not overwrite each other's summary.
func TestReactionSummaryUnderConcurrency(t *testing.T) {
	const n = 20
	f := setup(t, n, 1)
	comment := save(t, f.app, "comments", map[string]any{
		"documentId": f.docs[0].Id, "createdById": f.users[0].Id, "data": map[string]any{"type": "doc"},
	})
	updatedAt := comment.GetDateTime("updatedAt")

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := f.store.AddReaction(f.as(i), comment.Id, "👍"); err != nil {
				t.Error(err)
			}
			if i%2 == 0 {
				if err := f.store.AddReaction(f.as(i), comment.Id, "🎉"); err != nil {
					t.Error(err)
				}
			}
		}(i)
	}
	wg.Wait()

	summary := reactions(t, f.app, comment.Id)
	if len(summary) != 2 || len(summary["👍"]) != n || len(summary["🎉"]) != n/2 {
		t.Fatalf("unexpected summary %v", summary)
	}
	if c := count(t, f.app, "reactions"); c != n+n/2 {
		t.Fatalf("expected %d reactions, got %d", n+n/2, c)
	}
	reloaded, _ := f.app.FindRecordById("comments", comment.Id)
	if reloaded.GetDateTime("updatedAt").String() != updatedAt.String() {
		t.Fatalf("expected the summary update to leave updatedAt alone: %s, %s", updatedAt, reloaded.GetDateTime("updatedAt"))
	}

	// reactions.create is published but not stored, comments.add_reaction is both
	if c := len(storedEvents(t, f.app, "reactions.create")); c != 0 {
		t.Fatalf("expected no stored reactions.create, got %d", c)
	}
	if c := len(storedEvents(t, f.app, "comments.add_reaction")); c != n+n/2 {
		t.Fatalf("expected %d comments.add_reaction, got %d", n+n/2, c)
	}
	if got := f.pub.names(); got["reactions.create"] != n+n/2 || got["comments.add_reaction"] != n+n/2 {
		t.Fatalf("unexpected published events %v", got)
	}

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := f.store.RemoveReaction(f.as(i), comment.Id, "👍"); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	summary = reactions(t, f.app, comment.Id)
	if len(summary) != 1 || len(summary["🎉"]) != n/2 {
		t.Fatalf("unexpected summary after removing %v", summary)
	}
	if c := len(storedEvents(t, f.app, "comments.remove_reaction")); c != n {
		t.Fatalf("expected %d comments.remove_reaction, got %d", n, c)
	}
}

// Deleting a comment cascades to its reactions through PocketBase, which runs
// the reaction hooks (Postgres' ON DELETE CASCADE runs none). They find the
// comment gone and write nothing.
func TestCommentCascadeDeletesReactions(t *testing.T) {
	f := setup(t, 2, 1)
	comment := save(t, f.app, "comments", map[string]any{
		"documentId": f.docs[0].Id, "createdById": f.users[0].Id, "data": map[string]any{"type": "doc"},
	})
	for i := 0; i < 2; i++ {
		if err := f.store.AddReaction(f.as(i), comment.Id, "👍"); err != nil {
			t.Fatal(err)
		}
	}
	before := count(t, f.app, "events")
	if err := f.app.Delete(comment); err != nil {
		t.Fatal(err)
	}
	if c := count(t, f.app, "reactions"); c != 0 {
		t.Fatalf("expected reactions to be deleted, got %d", c)
	}
	if c := count(t, f.app, "events"); c != before {
		t.Fatalf("expected no new events, got %d", c-before)
	}
}

// Deleting a document cascades to its stars through PocketBase, which gives
// the cascade the app the delete ran with. The stars write no events even
// when the document's delete is audited, as Postgres' ON DELETE CASCADE.
func TestAuditedDeleteCascadesWithoutEvents(t *testing.T) {
	f := setup(t, 1, 1)
	if _, err := f.store.CreateStar(f.as(0), f.docs[0].Id, "", ""); err != nil {
		t.Fatal(err)
	}
	ctx := reqctx.WithEvent(f.as(0), reqctx.EventOptions{})
	if err := f.app.WithContext(ctx).Delete(f.docs[0]); err != nil {
		t.Fatal(err)
	}
	if c := count(t, f.app, "stars"); c != 0 {
		t.Fatalf("expected the star to be deleted, got %d", c)
	}
	if got := storedEvents(t, f.app, "stars.delete"); len(got) != 0 {
		t.Fatalf("expected no stars.delete events, got %d", len(got))
	}
}

func reactions(t *testing.T, app core.App, commentID string) map[string][]string {
	t.Helper()
	c, err := app.FindRecordById("comments", commentID)
	if err != nil {
		t.Fatal(err)
	}
	var list []repo.CommentReaction
	if err := c.UnmarshalJSONField("reactions", &list); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, r := range list {
		out[r.Emoji] = r.UserIDs
	}
	return out
}

// A collection audited twice would get two events per write, so a second
// registration panics (main.go once registered pins twice, through
// RegisterHooks and collections.Audited).
func TestRegisteringACollectionTwicePanics(t *testing.T) {
	f := setup(t, 1, 0)
	defer func() {
		if got := recover(); got != "events: pins is already registered" {
			t.Fatalf("expected the duplicate registration panic, got %v", got)
		}
	}()
	events.Register(f.app, f.pub, "pins")
}

// Hooks bound without tags would audit every collection, so registering no
// collection panics.
func TestRegisteringNoCollectionPanics(t *testing.T) {
	f := setup(t, 1, 0)
	defer func() {
		if got := recover(); got != "events: Register needs at least one collection" {
			t.Fatalf("expected the empty registration panic, got %v", got)
		}
	}()
	events.Register(f.app, f.pub)
}
