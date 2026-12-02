package revisions

import (
	"context"
	"encoding/json"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/collab"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Event names of document edits.
const (
	eventPublish   = "documents.publish"
	eventUpdate    = "documents.update"
	eventDelayed   = "documents.update.delayed"
	eventDebounced = "documents.update.debounced"
)

// Queue is what the processors need from the job queue (jobs.Queue): to
// queue a processor's job later, and to publish an event to processors.
type Queue interface {
	EnqueueWith(app core.App, name string, props any, opts jobs.Options) error
	events.Publisher
}

// Processors are DebounceProcessor and RevisionsProcessor.
type Processors struct {
	Deps  service.Deps
	Queue Queue
	// DebounceDelay is how long after an edit the document must stay
	// unchanged before documents.update.debounced is published.
	DebounceDelay time.Duration
}

// debounceName is the processor that RegisterTasks registers Debounce as.
const debounceName = "DebounceProcessor"

// RegisterTasks registers the processors on the queue. Revisions are made
// five minutes after the last edit, or 30 seconds in dev mode, as in Node.
func RegisterTasks(app core.App, q *jobs.Queue, deps service.Deps) {
	p := Processors{Deps: deps, Queue: q, DebounceDelay: 5 * time.Minute}
	if app.IsDev() {
		p.DebounceDelay = 30 * time.Second
	}
	q.Processor(debounceName, []string{eventUpdate, eventDelayed}, p.Debounce)
	q.Processor("RevisionsProcessor", []string{eventPublish, eventUpdate, eventDebounced}, p.Revisions)
}

// Debounce is DebounceProcessor: each documents.update comes back as
// documents.update.delayed after the delay, and only the delayed event of a
// document's last edit goes on as documents.update.debounced.
func (p Processors) Debounce(_ context.Context, app core.App, ev events.Event) error {
	switch ev.Name {
	case eventUpdate:
		ev.Name = eventDelayed
		return p.Queue.EnqueueWith(app, debounceName, ev, jobs.Options{Delay: p.DebounceDelay})

	case eventDelayed:
		doc, err := documents.Find(app, ev.DocumentID, false)
		if err != nil || doc == nil {
			return err
		}
		// A later edit queued its own delayed event.
		if doc.GetDateTime("updatedAt").Time().After(ev.CreatedAt) {
			return nil
		}
		ev.Name = eventDebounced
		return p.Queue.Publish(app, ev)
	}
	return nil
}

// Revisions is RevisionsProcessor: it makes a revision of the document when
// it is published, when its last collaborator leaves and once edits settle,
// unless nothing but comments changed since the last revision.
//
// Unlike the Node processor it schedules no DocumentUpdateTextTask: the
// collaboration store and the documents.* endpoints already save the
// document's Markdown text. Language detection is not ported.
func (p Processors) Revisions(ctx context.Context, app core.App, ev events.Event) error {
	if ev.Name == eventUpdate && ev.Data["done"] != true {
		return nil
	}
	doc, err := documents.Find(app, ev.DocumentID, true)
	if err != nil || doc == nil {
		return err
	}
	// Only a collaborative save carries the sequence of its last edit. Other
	// updates must not consume edits that are still pending.
	sequence, attributed := eventSequence(ev)

	same, err := p.sameAsLatest(ctx, app, doc)
	if err != nil {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		if same {
			// The edits are already in a revision.
			if attributed {
				return collab.ConsumeCollaborators(tx, doc.Id, sequence)
			}
			return nil
		}
		collaboratorIDs := []string{}
		if attributed {
			if collaboratorIDs, err = collab.Collaborators(tx, doc.Id, sequence); err != nil {
				return err
			}
		}
		ctx := reqctx.WithActor(ctx, reqctx.Actor{UserID: ev.ActorID, TeamID: ev.TeamID, AuthType: ev.AuthType, IP: ev.IP})
		if _, err := CreateFromDocument(ctx, tx, p.Deps.Events, doc, collaboratorIDs); err != nil {
			return err
		}
		if attributed {
			return collab.ConsumeCollaborators(tx, doc.Id, sequence)
		}
		return nil
	})
}

// sameAsLatest reports whether the document has the title and content of
// its latest revision, comments aside.
func (p Processors) sameAsLatest(ctx context.Context, app core.App, doc *core.Record) (bool, error) {
	latest, err := FindLatest(app, doc.Id)
	if err != nil || latest == nil || latest.GetString("title") != doc.GetString("title") {
		return false, err
	}
	a, err := content.DocumentData(ctx, p.Deps.Content, storedJSON(doc, "content"), doc.GetString("state"), doc.GetString("text"))
	if err != nil {
		return false, err
	}
	b, err := content.DocumentData(ctx, p.Deps.Content, storedJSON(latest, "content"), "", latest.GetString("text"))
	if err != nil {
		return false, err
	}
	return contentEqual(a, b, "comment")
}

// storedJSON returns a JSON field as stored, or nil when it is empty.
func storedJSON(rec *core.Record, field string) content.Data {
	if raw := rec.GetString(field); raw != "" && raw != "null" {
		return content.Data(raw)
	}
	return nil
}

// eventSequence reads data.collaborators, the attribution cutoff of a
// collaborative save.
func eventSequence(ev events.Event) (int64, bool) {
	switch v := ev.Data["collaborators"].(type) {
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	}
	return 0, false
}
