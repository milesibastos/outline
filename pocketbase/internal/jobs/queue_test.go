package jobs_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func newApp(t *testing.T) core.App {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	return app
}

func newQueue(t *testing.T, app core.App) *jobs.Queue {
	t.Helper()
	q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond, Concurrency: map[string]int{jobs.QueueTasks: 4}})
	t.Cleanup(q.Stop)
	return q
}

func start(t *testing.T, q *jobs.Queue) {
	t.Helper()
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
}

// eventually fails the test if cond does not hold within two seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type jobRow struct {
	Name      string `db:"name"`
	Status    string `db:"status"`
	Attempts  int    `db:"attempts"`
	LastError string `db:"lastError"`
}

func rows(t *testing.T, app core.App) []jobRow {
	t.Helper()
	var out []jobRow
	if err := app.DB().Select("name", "status", "attempts", "lastError").From(jobs.Collection).OrderBy("created").All(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

type props struct {
	N int `json:"n"`
}

func TestTaskRunsAndIsDeleted(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	got := make(chan int, 1)
	task := jobs.Define(q, "TestTask", jobs.TaskOptions{}, func(_ context.Context, _ core.App, p props) error {
		got <- p.N
		return nil
	})
	start(t, q)

	if err := task.Schedule(app, props{N: 7}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n != 7 {
			t.Fatalf("payload: got %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("task did not run")
	}
	eventually(t, "the job to be deleted", func() bool { return len(rows(t, app)) == 0 })
}

func TestRetriesWithBackoffThenFails(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	var calls atomic.Int32
	var failed atomic.Pointer[jobs.Job]
	jobs.Define(q, "Flaky", jobs.TaskOptions{
		MaxAttempts: 3,
		Backoff:     20 * time.Millisecond,
		OnFailed: func(_ context.Context, _ core.App, job *jobs.Job, _ error) {
			failed.Store(job)
		},
	}, func(context.Context, core.App, props) error {
		calls.Add(1)
		return errors.New("boom")
	})
	start(t, q)

	began := time.Now()
	if err := q.Enqueue(app, "Flaky", props{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the job to fail", func() bool { return failed.Load() != nil })
	// Two retries: 20ms, then 40ms.
	if elapsed := time.Since(began); elapsed < 60*time.Millisecond {
		t.Fatalf("retries did not back off: all attempts in %s", elapsed)
	}
	if calls.Load() != 3 {
		t.Fatalf("attempts: got %d, want 3", calls.Load())
	}
	if job := failed.Load(); job.Attempt != 3 || job.MaxAttempts != 3 {
		t.Fatalf("OnFailed job: %+v", job)
	}
	eventually(t, "the job to be marked failed", func() bool {
		r := rows(t, app)
		return len(r) == 1 && r[0].Status == jobs.StatusFailed
	})
	if r := rows(t, app)[0]; r.Attempts != 3 || r.LastError != "boom" {
		t.Fatalf("failed job: %+v", r)
	}

	if n, err := q.DeleteFailed(time.Now().Add(time.Second)); err != nil || n != 1 {
		t.Fatalf("DeleteFailed: %d, %v", n, err)
	}
}

func TestPanicIsAFailure(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	jobs.Define(q, "Panics", jobs.TaskOptions{MaxAttempts: 1}, func(context.Context, core.App, props) error {
		panic("oops")
	})
	start(t, q)
	if err := q.Enqueue(app, "Panics", props{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the job to be marked failed", func() bool {
		r := rows(t, app)
		return len(r) == 1 && r[0].Status == jobs.StatusFailed
	})
}

func TestEnqueueFollowsTheTransaction(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	var ran atomic.Int32
	jobs.Define(q, "InTx", jobs.TaskOptions{}, func(context.Context, core.App, props) error {
		ran.Add(1)
		return nil
	})
	start(t, q)

	rollback := errors.New("rollback")
	err := app.RunInTransaction(func(tx core.App) error {
		if err := q.Enqueue(tx, "InTx", props{}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := app.RunInTransaction(func(tx core.App) error {
		return q.Enqueue(tx, "InTx", props{N: 1})
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the committed job to run", func() bool { return ran.Load() == 1 && len(rows(t, app)) == 0 })
	time.Sleep(50 * time.Millisecond)
	if ran.Load() != 1 {
		t.Fatalf("the rolled back job ran: %d runs", ran.Load())
	}
}

func TestKeyDeduplicatesQueuedJobs(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	release := make(chan struct{})
	var ran atomic.Int32
	jobs.Define(q, "Keyed", jobs.TaskOptions{}, func(context.Context, core.App, props) error {
		ran.Add(1)
		<-release
		return nil
	})

	opts := jobs.Options{Key: "k"}
	for i := 0; i < 3; i++ {
		if err := q.EnqueueWith(app, "Keyed", props{}, opts); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(rows(t, app)); n != 1 {
		t.Fatalf("queued %d jobs with one key, want 1", n)
	}

	// While it runs the key is still taken; once done it is free again.
	start(t, q)
	eventually(t, "the job to start", func() bool { return ran.Load() == 1 })
	if err := q.EnqueueWith(app, "Keyed", props{}, opts); err != nil {
		t.Fatal(err)
	}
	if n := len(rows(t, app)); n != 1 {
		t.Fatalf("queued a duplicate of a running job: %d rows", n)
	}
	close(release)
	eventually(t, "the job to finish", func() bool { return len(rows(t, app)) == 0 })
	if err := q.EnqueueWith(app, "Keyed", props{}, opts); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second job to run", func() bool { return ran.Load() == 2 })
}

func TestDelayAndPriority(t *testing.T) {
	app := newApp(t)
	q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond}) // one worker
	t.Cleanup(q.Stop)
	var mu sync.Mutex
	var order []int
	jobs.Define(q, "Ordered", jobs.TaskOptions{}, func(_ context.Context, _ core.App, p props) error {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, p.N)
		return nil
	})
	enqueue := func(n int, opts jobs.Options) {
		t.Helper()
		if err := q.EnqueueWith(app, "Ordered", props{N: n}, opts); err != nil {
			t.Fatal(err)
		}
	}
	enqueue(1, jobs.Options{Delay: 100 * time.Millisecond, Priority: jobs.PriorityHigh})
	enqueue(2, jobs.Options{Priority: jobs.PriorityLow})
	enqueue(3, jobs.Options{Priority: jobs.PriorityHigh})
	start(t, q)

	eventually(t, "all jobs to run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(order) == 3
	})
	if order[0] != 3 || order[1] != 2 || order[2] != 1 {
		t.Fatalf("run order: %v, want [3 2 1]", order)
	}
}

func TestUnknownTaskWaitsForItsHandler(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	jobs.Define(q, "Known", jobs.TaskOptions{}, func(context.Context, core.App, props) error { return nil })
	start(t, q)
	if err := q.Enqueue(app, "NotPortedYetTask", props{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	r := rows(t, app)
	if len(r) != 1 || r[0].Status != jobs.StatusPending || r[0].Attempts != 0 {
		t.Fatalf("unknown task: %+v", r)
	}
}

func TestStopGivesTheAttemptBackAndStartResumes(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	var runs atomic.Int32
	jobs.Define(q, "Long", jobs.TaskOptions{MaxAttempts: 1}, func(ctx context.Context, _ core.App, _ props) error {
		if runs.Add(1) == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	start(t, q)
	if err := q.Enqueue(app, "Long", props{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the job to start", func() bool { return runs.Load() == 1 })
	q.Stop()
	if r := rows(t, app); len(r) != 1 || r[0].Status != jobs.StatusPending || r[0].Attempts != 0 {
		t.Fatalf("after stop: %+v", r)
	}

	// A crash leaves the job running; the next start puts it back.
	if _, err := app.NonconcurrentDB().Update(jobs.Collection, dbx.Params{"status": jobs.StatusRunning}, nil).Execute(); err != nil {
		t.Fatal(err)
	}
	start(t, q)
	eventually(t, "the job to run again", func() bool { return runs.Load() == 2 && len(rows(t, app)) == 0 })
}

func TestProcessorsGetTheirEvents(t *testing.T) {
	app := newApp(t)
	q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond})
	t.Cleanup(q.Stop)
	var mu sync.Mutex
	got := map[string][]string{}
	record := func(name string) func(context.Context, core.App, events.Event) error {
		return func(_ context.Context, _ core.App, ev events.Event) error {
			mu.Lock()
			defer mu.Unlock()
			got[name] = append(got[name], ev.Name+":"+ev.ModelID)
			return nil
		}
	}
	q.Processor("StarsProcessor", []string{"stars.create"}, record("StarsProcessor"))
	q.Processor("AllProcessor", []string{"*"}, record("AllProcessor"))
	start(t, q)

	_ = q.Publish(app, events.Event{Name: "stars.create", ModelID: "s1"})
	_ = q.Publish(app, events.Event{Name: "pins.create", ModelID: "p1"})

	eventually(t, "the processors to run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got["StarsProcessor"]) == 1 && len(got["AllProcessor"]) == 2
	})
	if got["StarsProcessor"][0] != "stars.create:s1" {
		t.Fatalf("StarsProcessor got %v", got["StarsProcessor"])
	}
}

// An idle queue sleeps until its next delayed job is due, not a whole poll.
func TestIdleQueueWakesForADelayedJob(t *testing.T) {
	app := newApp(t)
	q := jobs.New(app, jobs.Config{PollInterval: time.Hour})
	t.Cleanup(q.Stop)
	ran := make(chan struct{})
	jobs.Define(q, "Later", jobs.TaskOptions{}, func(context.Context, core.App, props) error {
		close(ran)
		return nil
	})
	start(t, q)
	if err := q.EnqueueWith(app, "Later", props{}, jobs.Options{Delay: 100 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatal("the delayed job did not run")
	}
}
