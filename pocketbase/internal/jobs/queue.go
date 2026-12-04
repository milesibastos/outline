// Package jobs runs Outline's background work from a SQLite table, in place
// of Bull and Redis (server/queues).
//
// A job is a row in the _jobs collection. Enqueue inserts it with the app it
// is given, so a job enqueued inside a transaction commits or rolls back with
// the data it is about: no job runs for a change that never happened, and no
// change is left without its job (Bull could lose either between the
// Postgres commit and the Redis write).
//
// Each queue has one dispatcher goroutine that claims the next due job with a
// single UPDATE ... RETURNING and hands it to one of the queue's workers.
// Claims go through PocketBase's single write connection, so two workers
// never get the same job. A job that fails is retried with exponential
// backoff until it runs out of attempts; then it stays in the table with
// status "failed" and its last error, for an admin to look at in the
// dashboard, and is deleted a week later. A job that succeeds is deleted.
//
// Like the rest of the Go server, this assumes one server process per
// database file: at start, jobs left "running" by a previous process are
// put back to "pending". The attempt they were on counts, so a job that
// keeps bringing the server down fails once it has used its attempts.
//
// What Outline's Node server has and where it went:
//
//   - BaseTask.schedule: Define, then Task.Schedule; or Queue.Enqueue by
//     the task's Node class name.
//   - BaseProcessor and the global event queue: Queue.Processor. Queue is an
//     events.Publisher, which queues one job per processor that wants the
//     event.
//   - CronTask and services/cron.ts: Queue.Cron, on PocketBase's app.Cron().
//   - jobId: Options.Key. priority, attempts, backoff: Options and TaskOptions.
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/events"
)

// Collection is the name of the jobs table.
const Collection = "_jobs"

// Job statuses. A job that succeeds is deleted, so it has no status.
const (
	StatusPending = "pending"
	StatusRunning = "running"
	StatusFailed  = "failed"
)

// Queue names, as in server/queues/index.ts. Each queue has its own workers,
// so slow tasks such as imports do not hold up event processors.
const (
	QueueTasks  = "tasks"
	QueueEvents = "events"
)

// Priorities, as TaskPriority in BaseTask.ts. A lower number runs first.
const (
	PriorityHigh       = 10
	PriorityNormal     = 20
	PriorityLow        = 30
	PriorityBackground = 40
)

// failedRetention is how long failed jobs are kept for inspection.
const failedRetention = 7 * 24 * time.Hour

// claimRetryWait is the longest a dispatcher waits after a failed claim
// before it tries again.
const claimRetryWait = time.Second

// Job is a job as a handler sees it.
type Job struct {
	ID string
	// Name is the task's or processor's name.
	Name    string
	Payload json.RawMessage
	// Attempt is the number of this attempt, from 1.
	Attempt int
	// MaxAttempts is how many attempts the job gets in all.
	MaxAttempts int
}

// Decode unmarshals the job's payload into v.
func (j *Job) Decode(v any) error {
	return json.Unmarshal(j.Payload, v)
}

// Handler runs a job. app is the server's app, not a transaction. ctx is
// cancelled when the job times out or the server shuts down.
type Handler func(ctx context.Context, app core.App, job *Job) error

// TaskOptions are how a task's jobs run, like BaseTask.options.
type TaskOptions struct {
	// Queue defaults to QueueTasks.
	Queue string
	// Priority defaults to PriorityNormal.
	Priority int
	// MaxAttempts defaults to 5. Set 1 for no retries.
	MaxAttempts int
	// Backoff is the delay before the first retry, doubled for each one
	// after it. Defaults to one minute.
	Backoff time.Duration
	// Timeout cancels the handler's context after this long. No limit when 0.
	Timeout time.Duration
	// OnFailed runs once the last attempt has failed, like BaseTask.onFailed.
	OnFailed func(ctx context.Context, app core.App, job *Job, err error)
}

func (o TaskOptions) withDefaults() TaskOptions {
	if o.Queue == "" {
		o.Queue = QueueTasks
	}
	if o.Priority == 0 {
		o.Priority = PriorityNormal
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 5
	}
	if o.Backoff <= 0 {
		o.Backoff = time.Minute
	}
	return o
}

// Options are the options of one enqueued job.
type Options struct {
	// Delay is how long to wait before the job may run.
	Delay time.Duration
	// Key de-duplicates jobs, like Bull's jobId: while a job with the same
	// name and key is pending or running, enqueuing another does nothing.
	Key string
	// Priority overrides the task's priority.
	Priority int
}

// Config configures the workers.
type Config struct {
	// Concurrency is the number of workers of each queue. Queues not listed
	// get one.
	Concurrency map[string]int
	// PollInterval is the longest an idle queue waits before looking for due
	// jobs again. Enqueuing wakes the queue, and a queue with delayed jobs
	// or retries sleeps until the next one is due, so this is only a safety
	// net. Defaults to one minute.
	PollInterval time.Duration
}

// ConfigFromEnv reads the worker counts from the Node server's
// WORKER_CONCURRENCY_EVENTS and WORKER_CONCURRENCY_TASKS, which default to 10.
func ConfigFromEnv() Config {
	n := func(name string) int {
		if v, err := strconv.Atoi(env.Get(name)); err == nil && v > 0 {
			return v
		}
		return 10
	}
	return Config{Concurrency: map[string]int{
		QueueEvents: n("WORKER_CONCURRENCY_EVENTS"),
		QueueTasks:  n("WORKER_CONCURRENCY_TASKS"),
	}}
}

// Queue enqueues and runs jobs.
type Queue struct {
	app core.App
	cfg Config

	// lifecycle serializes Start and Stop. mu guards only the fields below
	// it and is never held across a query: a transaction that holds the
	// write connection takes mu to enqueue.
	lifecycle  sync.Mutex
	mu         sync.RWMutex
	defs       map[string]*definition
	processors []*processor
	wake       map[string]chan struct{}

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type definition struct {
	name    string
	opts    TaskOptions
	handler Handler
}

// New returns a queue for app. Register handlers with Define, Processor and
// Cron, then Start it, or use Register, which starts and stops
// it with the app.
func New(app core.App, cfg Config) *Queue {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = time.Minute
	}
	return &Queue{
		app:  app,
		cfg:  cfg,
		defs: map[string]*definition{},
		wake: map[string]chan struct{}{},
	}
}

// Register returns a queue that starts with the app's server and stops when
// the app terminates, and that deletes failed jobs after a week.
func Register(app core.App, cfg Config) *Queue {
	q := New(app, cfg)
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if err := q.Start(); err != nil {
			return err
		}
		return se.Next()
	})
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		q.Stop()
		return e.Next()
	})
	app.Cron().MustAdd("outlineCleanupFailedJobs", "40 3 * * *", func() {
		if _, err := q.DeleteFailed(time.Now().Add(-failedRetention)); err != nil {
			app.Logger().Error("Failed to delete old failed jobs", "error", err)
		}
	})
	return q
}

// handle registers the handler of a task, by its name in the Node server
// (its class name), so jobs enqueued under that name run.
func (q *Queue) handle(name string, opts TaskOptions, h Handler) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.cancel != nil {
		// Start fixed the names each dispatcher claims, so this task's jobs
		// would never run.
		panic("jobs: " + name + " is registered after the queue started")
	}
	if _, ok := q.defs[name]; ok {
		panic("jobs: " + name + " is already registered")
	}
	q.defs[name] = &definition{name: name, opts: opts.withDefaults(), handler: h}
}

func (q *Queue) definition(name string) (*definition, bool) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	d, ok := q.defs[name]
	return d, ok
}

// Enqueue queues the task called name with props as its payload. Pass the
// transaction's app (e.App in a hook, or the app RunInTransaction gives) to
// enqueue the job in the same transaction as the change it is about.
//
// A task with no handler yet is queued anyway, under QueueTasks, and waits
// until a server with its handler runs, so features can enqueue work that is
// still being ported. Start moves it to its handler's queue.
func (q *Queue) Enqueue(app core.App, name string, props any) error {
	return q.EnqueueWith(app, name, props, Options{})
}

// Keyed is implemented by the props of a task whose jobs de-duplicate by a
// key of their own, like BaseTask.jobId. That key wins over Options.Key.
type Keyed interface {
	JobKey() string
}

// EnqueueWith is Enqueue with options.
func (q *Queue) EnqueueWith(app core.App, name string, props any, opts Options) error {
	if k, ok := props.(Keyed); ok {
		if key := k.JobKey(); key != "" {
			opts.Key = key
		}
	}
	payload, err := json.Marshal(props)
	if err != nil {
		return fmt.Errorf("jobs: encode %s: %w", name, err)
	}
	if err := q.insert(app, q.newRow(name, string(payload), opts)); err != nil {
		return fmt.Errorf("jobs: enqueue %s: %w", name, err)
	}
	return nil
}

// row is a job to insert.
type row struct {
	queue, name, payload, key string
	priority                  int
	delay                     time.Duration
}

// newRow is the job of the task called name, on its handler's queue with
// its priority unless opts sets one.
func (q *Queue) newRow(name, payload string, opts Options) row {
	r := row{queue: QueueTasks, name: name, payload: payload, priority: PriorityNormal, key: opts.Key, delay: opts.Delay}
	if d, ok := q.definition(name); ok {
		r.queue, r.priority = d.opts.Queue, d.opts.Priority
	} else {
		q.app.Logger().Warn("Queued a job with no handler; it waits until one is registered", "job", name)
	}
	if opts.Priority != 0 {
		r.priority = opts.Priority
	}
	return r
}

// insert inserts rows with one statement and wakes their queues once the
// transaction of app commits.
func (q *Queue) insert(app core.App, rows ...row) error {
	if len(rows) == 0 {
		return nil
	}
	now := types.NowDateTime()
	params := dbx.Params{"status": StatusPending, "now": now}
	values := make([]string, len(rows))
	var queues []string
	for i, r := range rows {
		p := func(field string, v any) string {
			key := field + strconv.Itoa(i)
			params[key] = v
			return "{:" + key + "}"
		}
		values[i] = "(" + p("id", core.GenerateDefaultRandomId()) + ", " + p("queue", r.queue) + ", " + p("name", r.name) + ", " +
			p("payload", r.payload) + ", {:status}, " + p("priority", r.priority) + ", " + p("key", r.key) + ", 0, " +
			p("runAt", now.Add(r.delay)) + ", '', {:now}, {:now})"
		if !slices.Contains(queues, r.queue) {
			queues = append(queues, r.queue)
		}
	}

	// OR IGNORE skips a job whose key is taken by a pending or running job
	// (the partial unique index on name and key), row by row.
	_, err := app.NonconcurrentDB().NewQuery(
		"INSERT OR IGNORE INTO {{" + Collection + "}} " +
			"([[id]], [[queue]], [[name]], [[payload]], [[status]], [[priority]], [[key]], [[attempts]], [[runAt]], [[lastError]], [[created]], [[updated]]) " +
			"VALUES " + strings.Join(values, ", "),
	).Bind(params).Execute()
	if err != nil {
		return err
	}
	// A delayed job also wakes the queue, so it can sleep until it is due.
	events.AfterCommit(app, func() {
		for _, queue := range queues {
			q.notify(queue)
		}
	})
	return nil
}

// notify wakes the queue's dispatcher, if it is waiting.
func (q *Queue) notify(queue string) {
	q.mu.RLock()
	ch := q.wake[queue]
	q.mu.RUnlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Start resets the jobs a previous process left running and starts the
// workers of every queue with a registered handler.
func (q *Queue) Start() error {
	q.lifecycle.Lock()
	defer q.lifecycle.Unlock()

	q.mu.RLock()
	started := q.cancel != nil
	queues := map[string][]string{}
	for name, d := range q.defs {
		queues[d.opts.Queue] = append(queues[d.opts.Queue], name)
	}
	q.mu.RUnlock()
	if started {
		return errors.New("jobs: already started")
	}

	_, err := q.app.NonconcurrentDB().NewQuery(
		"UPDATE {{" + Collection + "}} SET [[status]] = {:pending} WHERE [[status]] = {:running}",
	).Bind(dbx.Params{"pending": StatusPending, "running": StatusRunning}).Execute()
	if err != nil {
		return fmt.Errorf("jobs: reset running jobs: %w", err)
	}
	// Claims only look at a queue's own rows, so move jobs queued before
	// their handler existed (under QueueTasks), or before their task changed
	// queues, to the queue their handler runs on.
	for queue, names := range queues {
		in, params := namesIn(names)
		params["queue"] = queue
		params["pending"] = StatusPending
		_, err := q.app.NonconcurrentDB().NewQuery(
			"UPDATE {{" + Collection + "}} SET [[queue]] = {:queue} " +
				"WHERE [[status]] = {:pending} AND [[queue]] != {:queue} AND [[name]] IN " + in,
		).Bind(params).Execute()
		if err != nil {
			return fmt.Errorf("jobs: move jobs to queue %s: %w", queue, err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	wakes := map[string]chan struct{}{}
	q.mu.Lock()
	q.cancel = cancel
	for queue := range queues {
		wakes[queue] = make(chan struct{}, 1)
		q.wake[queue] = wakes[queue]
	}
	q.mu.Unlock()
	for queue, names := range queues {
		workers := q.cfg.Concurrency[queue]
		if workers <= 0 {
			workers = 1
		}
		q.wg.Add(1)
		go q.dispatch(ctx, queue, names, workers, wakes[queue])
	}
	return nil
}

// Stop stops claiming jobs, cancels the running ones and waits for them. A
// job cancelled this way runs again on the next start without losing an
// attempt.
func (q *Queue) Stop() {
	q.lifecycle.Lock()
	defer q.lifecycle.Unlock()
	q.mu.Lock()
	cancel := q.cancel
	q.cancel = nil
	q.wake = map[string]chan struct{}{}
	q.mu.Unlock()
	if cancel != nil {
		cancel()
		q.wg.Wait()
	}
}

// dispatch claims due jobs of queue and runs each on one of workers
// goroutines.
func (q *Queue) dispatch(ctx context.Context, queue string, names []string, workers int, wake <-chan struct{}) {
	defer q.wg.Done()
	slots := make(chan struct{}, workers)
	var running sync.WaitGroup
	defer running.Wait()

	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		// select picks either ready case at random, so check again: no
		// claims once Stop has begun.
		if ctx.Err() != nil {
			return
		}
		job, err := q.claim(queue, names)
		if err != nil {
			q.app.Logger().Error("Failed to claim a job", "queue", queue, "error", err)
		}
		if job == nil {
			<-slots
			wait := q.idleWait(queue, names)
			if err != nil {
				// The job that could not be claimed is due, so idleWait is
				// 0: wait anyway, or the loop spins while the error lasts.
				wait = max(wait, min(claimRetryWait, q.cfg.PollInterval))
			}
			timer.Reset(wait)
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-timer.C:
			}
			continue
		}
		running.Add(1)
		go func() {
			defer running.Done()
			defer func() { <-slots }()
			q.run(ctx, job)
		}()
	}
}

// idleWait is how long an idle queue sleeps: until its next pending job is
// due, at most PollInterval. It reads through the concurrent pool, so an
// idle queue does not hold the write connection.
func (q *Queue) idleWait(queue string, names []string) time.Duration {
	in, params := namesIn(names)
	params["queue"] = queue
	params["pending"] = StatusPending
	var next string
	err := q.app.DB().NewQuery(
		"SELECT COALESCE(MIN([[runAt]]), '') FROM {{" + Collection + "}} " +
			"WHERE [[queue]] = {:queue} AND [[status]] = {:pending} AND [[name]] IN " + in,
	).Bind(params).Row(&next)
	if err != nil || next == "" {
		return q.cfg.PollInterval
	}
	due, err := types.ParseDateTime(next)
	if err != nil {
		return q.cfg.PollInterval
	}
	return min(max(time.Until(due.Time()), 0), q.cfg.PollInterval)
}

// namesIn returns an IN list of placeholders for names, and its params.
func namesIn(names []string) (string, dbx.Params) {
	params := dbx.Params{}
	placeholders := make([]string, len(names))
	for i, name := range names {
		key := "n" + strconv.Itoa(i)
		params[key] = name
		placeholders[i] = "{:" + key + "}"
	}
	return "(" + strings.Join(placeholders, ", ") + ")", params
}

// claim marks the next due job of queue as running and returns it, or nil
// when none is due.
func (q *Queue) claim(queue string, names []string) (*Job, error) {
	in, params := namesIn(names)
	params["queue"] = queue
	params["pending"] = StatusPending
	params["running"] = StatusRunning
	params["now"] = types.NowDateTime()
	var row struct {
		ID       string `db:"id"`
		Name     string `db:"name"`
		Payload  string `db:"payload"`
		Attempts int    `db:"attempts"`
	}
	err := q.app.NonconcurrentDB().NewQuery(
		"UPDATE {{" + Collection + "}} SET [[status]] = {:running}, [[attempts]] = [[attempts]] + 1, [[updated]] = {:now} " +
			"WHERE [[id]] = (SELECT [[id]] FROM {{" + Collection + "}} " +
			"WHERE [[queue]] = {:queue} AND [[status]] = {:pending} AND [[runAt]] <= {:now} " +
			"AND [[name]] IN " + in + " " +
			"ORDER BY [[priority]], [[runAt]] LIMIT 1) " +
			// A job added in the dashboard can have a NULL payload, which
			// would fail the scan after the row is already marked running.
			"RETURNING [[id]], [[name]], COALESCE([[payload]], 'null') AS [[payload]], [[attempts]]",
	).Bind(params).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Job{ID: row.ID, Name: row.Name, Payload: json.RawMessage(row.Payload), Attempt: row.Attempts}, nil
}

// run runs a claimed job and records the outcome.
func (q *Queue) run(ctx context.Context, job *Job) {
	d, ok := q.definition(job.Name)
	if !ok {
		// Claims only pick registered names.
		return
	}
	job.MaxAttempts = d.opts.MaxAttempts
	runCtx := ctx
	if d.opts.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, d.opts.Timeout)
		defer cancel()
	}

	var err error
	switch {
	case ctx.Err() != nil:
		// A job claimed while Stop was starting does not start at all.
		err = ctx.Err()
	case job.Attempt > job.MaxAttempts:
		// Claims count every attempt, and only a graceful stop gives one
		// back, so the process died during the last attempt. Running the
		// job again could bring the server down again, on every start: fail
		// it, as Bull fails a job that stalled too often.
		err = fmt.Errorf("no attempts left (attempt %d of %d): the server stopped while an earlier attempt ran", job.Attempt, job.MaxAttempts)
	default:
		err = safeCall(runCtx, q.app, job, d.handler)
	}
	switch {
	case err == nil:
		err = q.exec("DELETE FROM {{"+Collection+"}} WHERE [[id]] = {:id}", dbx.Params{"id": job.ID})
	case ctx.Err() != nil:
		// Shutting down: give the attempt back.
		err = q.exec("UPDATE {{"+Collection+"}} SET [[status]] = {:pending}, [[attempts]] = [[attempts]] - 1 WHERE [[id]] = {:id}",
			dbx.Params{"id": job.ID, "pending": StatusPending})
	case job.Attempt < job.MaxAttempts:
		delay := backoff(d.opts.Backoff, job.Attempt)
		q.app.Logger().Warn("Job failed, retrying", "job", job.Name, "id", job.ID, "attempt", job.Attempt, "retryIn", delay.String(), "error", err)
		err = q.finish(job.ID, StatusPending, types.NowDateTime().Add(delay), err)
		// The dispatcher may be asleep until a later job, or a whole poll,
		// as it went idle while this job was running: wake it so it sleeps
		// until the retry is due.
		q.notify(d.opts.Queue)
	default:
		q.app.Logger().Error("Job failed", "job", job.Name, "id", job.ID, "attempts", job.Attempt, "error", err)
		// Record the failure first, so an OnFailed that brings the server
		// down cannot leave the job to run again.
		jobErr := err
		err = q.finish(job.ID, StatusFailed, types.NowDateTime(), jobErr)
		if d.opts.OnFailed != nil {
			q.onFailed(ctx, d, job, jobErr)
		}
	}
	if err != nil {
		q.app.Logger().Error("Failed to record a job's outcome", "job", job.Name, "id", job.ID, "error", err)
	}
}

// onFailed runs the task's OnFailed, turning a panic into a log entry, as
// safeCall does for the handler.
func (q *Queue) onFailed(ctx context.Context, d *definition, job *Job, jobErr error) {
	defer func() {
		if r := recover(); r != nil {
			q.app.Logger().Error("OnFailed panicked", "job", job.Name, "id", job.ID, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
		}
	}()
	d.opts.OnFailed(ctx, q.app, job, jobErr)
}

// backoff is the delay before the retry after attempt: base, doubled for
// each attempt after the first, stopping before it would overflow.
func backoff(base time.Duration, attempt int) time.Duration {
	delay := base
	for i := 1; i < attempt && delay <= math.MaxInt64/2; i++ {
		delay *= 2
	}
	return delay
}

func (q *Queue) finish(id, status string, runAt types.DateTime, jobErr error) error {
	return q.exec(
		"UPDATE {{"+Collection+"}} SET [[status]] = {:status}, [[runAt]] = {:runAt}, [[lastError]] = {:error}, [[updated]] = {:now} WHERE [[id]] = {:id}",
		dbx.Params{"id": id, "status": status, "runAt": runAt, "error": jobErr.Error(), "now": types.NowDateTime()},
	)
}

func (q *Queue) exec(query string, params dbx.Params) error {
	_, err := q.app.NonconcurrentDB().NewQuery(query).Bind(params).Execute()
	return err
}

// DeleteFailed deletes the failed jobs last updated before cutoff and
// returns how many it deleted.
func (q *Queue) DeleteFailed(cutoff time.Time) (int64, error) {
	before, _ := types.ParseDateTime(cutoff)
	res, err := q.app.NonconcurrentDB().NewQuery(
		"DELETE FROM {{" + Collection + "}} WHERE [[status]] = {:failed} AND [[updated]] < {:cutoff}",
	).Bind(dbx.Params{"failed": StatusFailed, "cutoff": before}).Execute()
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// safeCall runs h, turning a panic into an error so one bad job cannot stop
// the server.
func safeCall(ctx context.Context, app core.App, job *Job, h Handler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return h(ctx, app, job)
}
