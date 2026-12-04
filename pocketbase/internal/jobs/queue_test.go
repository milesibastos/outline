package jobs_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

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

// keyedProps name their own job key, as a Node task's jobId does.
type keyedProps struct{ ID string }

func (p keyedProps) JobKey() string { return "keyed:" + p.ID }

func TestPropsKeyDeduplicatesQueuedJobs(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	jobs.Define(q, "SelfKeyed", jobs.TaskOptions{}, func(context.Context, core.App, keyedProps) error { return nil })

	for _, p := range []keyedProps{{"a"}, {"a"}, {"b"}} {
		// The props' key wins over the options' key.
		if err := q.EnqueueWith(app, "SelfKeyed", p, jobs.Options{Key: "ignored"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(rows(t, app)); n != 2 {
		t.Fatalf("queued %d jobs for two keys, want 2", n)
	}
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

// A retry wakes a queue that went idle while the job ran, rather than
// waiting for the next poll. With one worker the dispatcher would wait for
// the job's slot instead of going idle, so this needs two.
func TestRetryWakesAnIdleQueue(t *testing.T) {
	app := newApp(t)
	q := jobs.New(app, jobs.Config{PollInterval: time.Hour, Concurrency: map[string]int{jobs.QueueTasks: 2}})
	t.Cleanup(q.Stop)
	var calls atomic.Int32
	done := make(chan struct{})
	jobs.Define(q, "FailsOnce", jobs.TaskOptions{MaxAttempts: 2, Backoff: 20 * time.Millisecond}, func(context.Context, core.App, props) error {
		if calls.Add(1) == 1 {
			// Long enough for the queue to go idle while this attempt runs.
			time.Sleep(100 * time.Millisecond)
			return errors.New("boom")
		}
		close(done)
		return nil
	})
	start(t, q)
	if err := q.Enqueue(app, "FailsOnce", props{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("the retry did not run: %d calls", calls.Load())
	}
}

// A job whose last attempt was cut short by a crash fails at the next start
// without running again, so it cannot crash the server on every start.
func TestJobWithNoAttemptsLeftFailsWithoutRunning(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	var ran atomic.Int32
	var failed atomic.Pointer[jobs.Job]
	jobs.Define(q, "Crashes", jobs.TaskOptions{
		MaxAttempts: 1,
		OnFailed: func(_ context.Context, _ core.App, job *jobs.Job, _ error) {
			failed.Store(job)
		},
	}, func(context.Context, core.App, props) error {
		ran.Add(1)
		return nil
	})
	if err := q.Enqueue(app, "Crashes", props{}); err != nil {
		t.Fatal(err)
	}
	// The process died during the only attempt.
	if _, err := app.NonconcurrentDB().Update(jobs.Collection, dbx.Params{"status": jobs.StatusRunning, "attempts": 1}, nil).Execute(); err != nil {
		t.Fatal(err)
	}
	start(t, q)
	eventually(t, "the job to be marked failed", func() bool {
		r := rows(t, app)
		return len(r) == 1 && r[0].Status == jobs.StatusFailed
	})
	if ran.Load() != 0 {
		t.Fatal("the job ran past its attempts")
	}
	eventually(t, "OnFailed to run", func() bool { return failed.Load() != nil })
}

// A panic in OnFailed is logged, and the job is still marked failed.
func TestOnFailedPanicDoesNotStopTheServer(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	jobs.Define(q, "FailsBadly", jobs.TaskOptions{
		MaxAttempts: 1,
		OnFailed: func(context.Context, core.App, *jobs.Job, error) {
			panic("oops")
		},
	}, func(context.Context, core.App, props) error {
		return errors.New("boom")
	})
	start(t, q)
	if err := q.Enqueue(app, "FailsBadly", props{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the job to be marked failed", func() bool {
		r := rows(t, app)
		return len(r) == 1 && r[0].Status == jobs.StatusFailed && r[0].LastError == "boom"
	})
}

// A job queued before its handler existed runs once the handler is
// registered, even on another queue.
func TestUnknownTaskRunsOnItsHandlersQueue(t *testing.T) {
	app := newApp(t)
	q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond})
	t.Cleanup(q.Stop)
	if err := q.Enqueue(app, "PortedLater", props{N: 3}); err != nil {
		t.Fatal(err)
	}
	got := make(chan int, 1)
	jobs.Define(q, "PortedLater", jobs.TaskOptions{Queue: jobs.QueueEvents}, func(_ context.Context, _ core.App, p props) error {
		got <- p.N
		return nil
	})
	start(t, q)
	select {
	case n := <-got:
		if n != 3 {
			t.Fatalf("payload: got %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the job queued before its handler did not run")
	}
}

// Registering a task once the queue runs panics: its jobs would never run.
func TestRegisteringAfterStartPanics(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	jobs.Define(q, "Early", jobs.TaskOptions{}, func(context.Context, core.App, props) error { return nil })
	start(t, q)
	defer func() {
		if recover() == nil {
			t.Fatal("expected a panic")
		}
	}()
	jobs.Define(q, "Late", jobs.TaskOptions{}, func(context.Context, core.App, props) error { return nil })
}

// A job added without a payload, as the dashboard can, runs with zero props.
func TestJobWithoutPayloadRuns(t *testing.T) {
	app := newApp(t)
	q := newQueue(t, app)
	got := make(chan int, 1)
	jobs.Define(q, "NoPayload", jobs.TaskOptions{}, func(_ context.Context, _ core.App, p props) error {
		got <- p.N
		return nil
	})
	runAt := time.Now().Add(-time.Second).UTC().Format("2006-01-02 15:04:05.000Z")
	if _, err := app.NonconcurrentDB().Insert(jobs.Collection, dbx.Params{
		"queue": jobs.QueueTasks, "name": "NoPayload", "status": jobs.StatusPending, "runAt": runAt,
	}).Execute(); err != nil {
		t.Fatal(err)
	}
	start(t, q)
	select {
	case n := <-got:
		if n != 0 {
			t.Fatalf("payload: got %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("the job did not run: %+v", rows(t, app))
	}
}

// A claim that keeps failing does not spin, though the job it cannot claim
// is due.
func TestFailingClaimsBackOff(t *testing.T) {
	app := newApp(t)
	q := jobs.New(app, jobs.Config{PollInterval: time.Hour})
	t.Cleanup(q.Stop)
	jobs.Define(q, "Unclaimable", jobs.TaskOptions{}, func(context.Context, core.App, props) error { return nil })
	if err := q.Enqueue(app, "Unclaimable", props{}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.NonconcurrentDB().NewQuery(
		"CREATE TRIGGER fail_claims BEFORE UPDATE ON " + jobs.Collection + " BEGIN SELECT RAISE(ABORT, 'claims fail'); END",
	).Execute(); err != nil {
		t.Fatal(err)
	}
	db, ok := app.NonconcurrentDB().(*dbx.DB)
	if !ok {
		t.Fatalf("unexpected builder %T", app.NonconcurrentDB())
	}
	var claims atomic.Int32
	db.QueryLogFunc = func(_ context.Context, _ time.Duration, sql string, _ *sql.Rows, _ error) {
		if strings.Contains(sql, "RETURNING") {
			claims.Add(1)
		}
	}
	t.Cleanup(func() { db.QueryLogFunc = nil })
	start(t, q)
	time.Sleep(200 * time.Millisecond)
	if n := claims.Load(); n == 0 || n > 2 {
		t.Fatalf("%d claims in 200ms, want 1 or 2", n)
	}
}
