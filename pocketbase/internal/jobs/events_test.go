package jobs_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// An audit event is queued for processors in the change's transaction, so it
// is never queued for a change that rolled back.
func TestEventsAreQueuedInTheChangesTransaction(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	var got atomic.Pointer[events.Event]
	q.Processor("TeamsProcessor", []string{"teams.create"}, func(_ context.Context, _ core.App, ev events.Event) error {
		got.Store(&ev)
		return nil
	})
	events.Register(app, q, "teams")
	start(t, q)

	teams, err := app.FindCollectionByNameOrId("teams")
	if err != nil {
		t.Fatal(err)
	}
	ctx := reqctx.WithEvent(context.Background(), reqctx.EventOptions{})
	save := func(fail bool) (*core.Record, error) {
		team := core.NewRecord(teams)
		team.Set("name", "Acme")
		err := app.RunInTransaction(func(tx core.App) error {
			if err := tx.WithContext(ctx).Save(team); err != nil {
				return err
			}
			if n, _ := tx.CountRecords(jobs.Collection, dbx.HashExp{"name": "TeamsProcessor"}); n != 1 {
				t.Errorf("the event's job is not in the transaction: %d jobs", n)
			}
			if fail {
				return errors.New("rollback")
			}
			return nil
		})
		return team, err
	}

	if _, err := save(true); err == nil {
		t.Fatal("expected the rollback error")
	}
	if n, _ := app.CountRecords(jobs.Collection); n != 0 {
		t.Fatalf("a rolled back change left %d jobs", n)
	}

	team, err := save(false)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the processor to get the event", func() bool { return got.Load() != nil })
	if ev := got.Load(); ev.Name != "teams.create" || ev.ModelID != team.Id || ev.ID == "" {
		t.Fatalf("event: %+v", ev)
	}
}

// A processor with shouldQueue only gets a job for the events it accepts,
// and shouldQueue sees the publishing transaction's app.
func TestProcessorShouldQueueFiltersEvents(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	var seen atomic.Int32
	q.ProcessorWith("PickyProcessor", []string{"*"}, jobs.ProcessorOptions{ShouldQueue: func(tx core.App, ev events.Event) bool {
		seen.Add(1)
		return tx != nil && ev.ModelID == "wanted"
	}}, func(context.Context, core.App, events.Event) error { return nil })
	q.Processor("AllProcessor", []string{"*"}, func(context.Context, core.App, events.Event) error { return nil })

	for _, id := range []string{"wanted", "other"} {
		if err := q.Publish(app, events.Event{Name: "stars.create", ModelID: id}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(name string) int64 {
		n, _ := app.CountRecords(jobs.Collection, dbx.HashExp{"name": name})
		return n
	}
	if seen.Load() != 2 || count("PickyProcessor") != 1 || count("AllProcessor") != 2 {
		t.Fatalf("shouldQueue ran %d times; jobs: picky %d, all %d", seen.Load(), count("PickyProcessor"), count("AllProcessor"))
	}
}

// Every processor of an event gets its own job, inserted together, and runs
// with the whole event.
func TestPublishQueuesEveryProcessor(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	names := []string{"FirstProcessor", "SecondProcessor", "ThirdProcessor"}
	var got sync.Map
	for _, name := range names {
		q.Processor(name, []string{"documents.update"}, func(_ context.Context, _ core.App, ev events.Event) error {
			got.Store(name, ev)
			return nil
		})
	}
	ev := events.Event{Name: "documents.update", DocumentID: "doc", Data: map[string]any{"done": true}}
	if err := q.Publish(app, ev); err != nil {
		t.Fatal(err)
	}
	if n, _ := app.CountRecords(jobs.Collection, dbx.HashExp{"queue": jobs.QueueEvents}); n != 3 {
		t.Fatalf("expected 3 jobs on the events queue, got %d", n)
	}
	start(t, q)
	for _, name := range names {
		eventually(t, name+" to run", func() bool { _, ok := got.Load(name); return ok })
		v, _ := got.Load(name)
		if e := v.(events.Event); e.DocumentID != "doc" || e.Data["done"] != true {
			t.Fatalf("%s got %+v", name, e)
		}
	}
}
