package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
)

// Task is a typed handle on a task registered with Define.
type Task[T any] struct {
	q    *Queue
	name string
}

// Define registers a task called name (the Node class name, such as
// "ExportJSONTask") whose payload is a T, and returns a handle to schedule
// it with.
func Define[T any](q *Queue, name string, opts TaskOptions, perform func(ctx context.Context, app core.App, props T) error) Task[T] {
	q.handle(name, opts, func(ctx context.Context, app core.App, job *Job) error {
		var props T
		if err := job.Decode(&props); err != nil {
			return fmt.Errorf("decode %s payload: %w", name, err)
		}
		return perform(ctx, app, props)
	})
	return Task[T]{q: q, name: name}
}

// Schedule queues the task, like BaseTask.schedule. See Queue.Enqueue for
// which app to pass.
func (t Task[T]) Schedule(app core.App, props T) error {
	return t.q.Enqueue(app, t.name, props)
}

// ScheduleWith is Schedule with options.
func (t Task[T]) ScheduleWith(app core.App, props T, opts Options) error {
	return t.q.EnqueueWith(app, t.name, props, opts)
}

// processor is a registered event processor.
type processor struct {
	name   string
	events []string

	// shouldQueue, when set, decides whether an event is queued at all.
	shouldQueue func(app core.App, ev events.Event) bool
}

// Processor registers an event processor, like a BaseProcessor subclass:
// each published event whose name is in eventNames (or any event, with
// "*") is queued as its own job on QueueEvents, retried 5 times from 10
// seconds as processorEventQueue does.
func (q *Queue) Processor(name string, eventNames []string, perform func(ctx context.Context, app core.App, ev events.Event) error) {
	q.ProcessorWith(name, eventNames, ProcessorOptions{}, perform)
}

// ProcessorIf is ProcessorWith with only ShouldQueue.
func (q *Queue) ProcessorIf(name string, eventNames []string, shouldQueue func(app core.App, ev events.Event) bool, perform func(ctx context.Context, app core.App, ev events.Event) error) {
	q.ProcessorWith(name, eventNames, ProcessorOptions{ShouldQueue: shouldQueue}, perform)
}

// ProcessorOptions are the options of a processor registered with
// ProcessorWith.
type ProcessorOptions struct {
	// ShouldQueue, when set, decides whether an event the processor
	// matches is queued at all, so processors that ignore most events do
	// not create a job for each. It runs in the publishing transaction,
	// with its app.
	ShouldQueue func(app core.App, ev events.Event) bool

	// OnFailed runs with the event once the last attempt has failed, like
	// BaseProcessor.onFailed.
	OnFailed func(ctx context.Context, app core.App, ev events.Event, err error)
}

// ProcessorWith is Processor with options.
func (q *Queue) ProcessorWith(name string, eventNames []string, opts ProcessorOptions, perform func(ctx context.Context, app core.App, ev events.Event) error) {
	taskOpts := TaskOptions{Queue: QueueEvents, Backoff: 10 * time.Second}
	if opts.OnFailed != nil {
		taskOpts.OnFailed = func(ctx context.Context, app core.App, job *Job, err error) {
			var ev events.Event
			if job.Decode(&ev) == nil {
				opts.OnFailed(ctx, app, ev, err)
			}
		}
	}
	Define(q, name, taskOpts, perform)
	q.mu.Lock()
	defer q.mu.Unlock()
	q.processors = append(q.processors, &processor{name: name, events: eventNames, shouldQueue: opts.ShouldQueue})
}

// Publish queues ev for every processor that handles it, with app, so
// inside the transaction of the change the event is about. The jobs go in
// with one insert. It implements events.Publisher.
func (q *Queue) Publish(app core.App, ev events.Event) error {
	q.mu.RLock()
	var matched []*processor
	for _, p := range q.processors {
		if slices.Contains(p.events, ev.Name) || slices.Contains(p.events, "*") {
			matched = append(matched, p)
		}
	}
	q.mu.RUnlock()

	if len(matched) == 0 {
		return nil
	}
	encoded, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("jobs: encode %s: %w", ev.Name, err)
	}
	payload := string(encoded)

	// shouldQueue may query the database, so it runs outside the lock.
	var rows []row
	for _, p := range matched {
		if p.shouldQueue == nil || p.shouldQueue(app, ev) {
			rows = append(rows, q.newRow(p.name, payload, Options{}))
		}
	}
	if err := q.insert(app, rows...); err != nil {
		return fmt.Errorf("queue %s: %w", ev.Name, err)
	}
	return nil
}

var _ events.Publisher = (*Queue)(nil)

// Interval is how often a cron task runs, as TaskInterval in CronTask.ts.
type Interval int

const (
	Hourly Interval = iota
	Daily
)

// CronProps is the payload of a cron task's job.
type CronProps struct {
	// Limit is the most items one run should process.
	Limit int `json:"limit"`
	// ScheduledAt is when the run was scheduled. Base time-of-day decisions
	// on it rather than on when the job runs.
	ScheduledAt time.Time `json:"scheduledAt"`
}

// defaultCronLimit is the limit services/cron.ts gives tasks with none.
const defaultCronLimit = 10000

// Cron registers a cron task, like a CronTask subclass: app.Cron() queues it
// every hour or day, and it runs as a job with CronTask's options (one
// attempt, background priority). A run is skipped while the previous one is
// still queued or running. limit 0 means 10000.
//
// Start times are spread over the first 10 minutes of the hour, or the first
// 30 minutes of the day (UTC), by the task's name, so heavy cleanups do not
// all start at once, as CronTask.getStaggerDelay does.
func (q *Queue) Cron(name string, every Interval, limit int, perform func(ctx context.Context, app core.App, props CronProps) error) {
	if limit <= 0 {
		limit = defaultCronLimit
	}
	task := Define(q, name, TaskOptions{MaxAttempts: 1, Priority: PriorityBackground}, perform)
	q.app.Cron().MustAdd(name, cronExpr(name, every), func() {
		props := CronProps{Limit: limit, ScheduledAt: time.Now().UTC()}
		if err := task.ScheduleWith(q.app, props, Options{Key: "cron"}); err != nil {
			q.app.Logger().Error("Failed to queue a cron task", "job", name, "error", err)
		}
	})
}

// cronExpr returns the cron expression of a task: a fixed minute derived
// from its name.
func cronExpr(name string, every Interval) string {
	h := fnv.New32a()
	h.Write([]byte(name))
	if every == Daily {
		return fmt.Sprintf("%d 0 * * *", h.Sum32()%30)
	}
	return fmt.Sprintf("%d * * * *", h.Sum32()%10)
}
