// Package events writes Outline's audit events for record changes and
// publishes them once the change has committed.
//
// In Outline, Model.insertEvent (server/models/base/Model.ts) runs in the
// AfterCreate/AfterUpdate/AfterDestroy hooks, inside the caller's
// transaction, and Event's AfterSave hook queues the event for processors
// after the commit. Here the same two steps are PocketBase record hooks:
//
//  1. OnRecordCreate/Update/Delete wrap the write. After the write succeeds
//     the event row is inserted with e.App, which is the transaction's app,
//     so the change and its event commit or roll back together.
//  2. Publishing is registered with the transaction's OnComplete callback
//     and only runs when the transaction committed, like Sequelize's
//     afterCommit. Outside a transaction it runs at once.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// Collection is the name of the audit log collection.
const Collection = "events"

// Changes is the changeset stored on an event: the changed fields' new
// values and their previous values.
type Changes struct {
	Attributes map[string]any `json:"attributes"`
	Previous   map[string]any `json:"previous"`
}

// Event is an audit event, as stored and as published.
type Event struct {
	ID           string         `json:"id,omitempty"`
	Name         string         `json:"name"`
	ModelID      string         `json:"modelId,omitempty"`
	CollectionID string         `json:"collectionId,omitempty"`
	DocumentID   string         `json:"documentId,omitempty"`
	UserID       string         `json:"userId,omitempty"`
	TeamID       string         `json:"teamId,omitempty"`
	ActorID      string         `json:"actorId,omitempty"`
	AuthType     string         `json:"authType,omitempty"`
	IP           string         `json:"ip,omitempty"`
	Changes      *Changes       `json:"changes,omitempty"`
	Data         map[string]any `json:"data,omitempty"`
	CreatedAt    time.Time      `json:"createdAt"`
}

// Publisher receives events after their transaction commits. It stands in
// for Outline's Bull queue (globalEventQueue). Publish must not fail the
// request: PocketBase joins errors from post-commit callbacks into the
// transaction's result even though the data is already committed, so
// implementations should log and retry on their own.
type Publisher interface {
	Publish(ctx context.Context, e Event)
}

// PublisherFunc adapts a function to Publisher.
type PublisherFunc func(ctx context.Context, e Event)

// Publish calls f.
func (f PublisherFunc) Publish(ctx context.Context, e Event) { f(ctx, e) }

// Register audits creates, updates and deletes of records in the given
// collections. It binds at a low priority so that it wraps the other hooks
// on those collections: an error from any of them fails the write before
// its event is written.
func Register(app core.App, pub Publisher, collections ...string) {
	const priority = -50

	app.OnRecordCreate(collections...).Bind(hookHandler(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return record(e.Context, e.App, pub, e.Record, "create", createChanges(e.Record))
	}, priority))

	app.OnRecordUpdate(collections...).Bind(hookHandler(func(e *core.RecordEvent) error {
		// compute before the write, which refreshes the record's original
		changes := updateChanges(e.Record)
		if err := e.Next(); err != nil {
			return err
		}
		return record(e.Context, e.App, pub, e.Record, "update", changes)
	}, priority))

	app.OnRecordDelete(collections...).Bind(hookHandler(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return record(e.Context, e.App, pub, e.Record, "delete", nil)
	}, priority))
}

// Record writes and publishes an event for a change made outside of a record
// save, such as a raw update. It does nothing when ctx carries no event
// options.
func Record(ctx context.Context, app core.App, pub Publisher, rec *core.Record, name string, changes *Changes) error {
	return record(ctx, app, pub, rec, name, changes)
}

func record(ctx context.Context, app core.App, pub Publisher, rec *core.Record, name string, changes *Changes) error {
	opts, ok := reqctx.EventFrom(ctx)
	if !ok {
		return nil
	}
	if strings.Contains(opts.Name, ".") {
		return fmt.Errorf("events: name %q must not include a period, the namespace is prefixed", opts.Name)
	}
	if opts.Name != "" {
		name = opts.Name
	}
	actor, _ := reqctx.ActorFrom(ctx)

	ev := Event{
		Name:         rec.Collection().Name + "." + name,
		ModelID:      rec.Id,
		CollectionID: field(rec, "outlineCollectionId"),
		DocumentID:   field(rec, "documentId"),
		UserID:       opts.UserID,
		TeamID:       field(rec, "teamId"),
		ActorID:      actor.UserID,
		AuthType:     actor.AuthType,
		IP:           actor.IP,
		Changes:      changes,
		Data:         opts.Data,
		CreatedAt:    time.Now().UTC(),
	}
	if ev.UserID == "" {
		ev.UserID = field(rec, "userId")
	}
	if ev.TeamID == "" {
		ev.TeamID = actor.TeamID
	}
	if ev.TeamID == "" {
		// Outline looks the team up from the document or collection here, for
		// models like memberships that have neither a team nor an actor.
		ev.TeamID = parentTeam(app, ev.DocumentID, ev.CollectionID)
	}

	if !opts.SkipPersist {
		c, err := app.FindCachedCollectionByNameOrId(Collection)
		if err != nil {
			return err
		}
		row := core.NewRecord(c)
		row.Load(map[string]any{
			"name":                ev.Name,
			"modelId":             ev.ModelID,
			"outlineCollectionId": ev.CollectionID,
			"documentId":          ev.DocumentID,
			"userId":              ev.UserID,
			"teamId":              ev.TeamID,
			"actorId":             ev.ActorID,
			"authType":            ev.AuthType,
			"ip":                  ev.IP,
			"data":                ev.Data,
		})
		if changes != nil {
			row.Set("changes", changes)
		}
		// Save without the event options, or the event would audit itself.
		if err := app.SaveWithContext(reqctx.WithoutEvent(ctx), row); err != nil {
			return fmt.Errorf("events: insert %s: %w", ev.Name, err)
		}
		ev.ID = row.Id
		ev.CreatedAt = row.GetDateTime("createdAt").Time()
	}

	afterCommit(app, func() { pub.Publish(context.WithoutCancel(ctx), ev) })
	return nil
}

// afterCommit runs fn once the app's transaction commits, or at once when the
// app is not in a transaction. Nested RunInTransaction calls reuse the outer
// transaction, so fn always waits for the outermost commit.
func afterCommit(app core.App, fn func()) {
	if !app.IsTransactional() {
		fn()
		return
	}
	app.TxInfo().OnComplete(func(txErr error) error {
		if txErr == nil {
			fn()
		}
		return nil
	})
}

func field(rec *core.Record, name string) string {
	if rec.Collection().Fields.GetByName(name) == nil {
		return ""
	}
	return rec.GetString(name)
}

func parentTeam(app core.App, documentID, collectionID string) string {
	var name, id string
	switch {
	case documentID != "":
		name, id = "documents", documentID
	case collectionID != "":
		name, id = "collections", collectionID
	default:
		return ""
	}
	parent, err := app.FindRecordById(name, id)
	if err != nil {
		return ""
	}
	return parent.GetString("teamId")
}

// createChanges lists the fields a new record was created with.
func createChanges(rec *core.Record) *Changes {
	c := &Changes{Attributes: map[string]any{}, Previous: map[string]any{}}
	for _, f := range rec.Collection().Fields {
		if skipField(f) {
			continue
		}
		if v := rec.Get(f.GetName()); !isZero(v) {
			c.Attributes[f.GetName()] = v
		}
	}
	return orNil(c)
}

// updateChanges lists the fields that differ from the record's original.
func updateChanges(rec *core.Record) *Changes {
	orig := rec.Original()
	c := &Changes{Attributes: map[string]any{}, Previous: map[string]any{}}
	for _, f := range rec.Collection().Fields {
		if skipField(f) {
			continue
		}
		name := f.GetName()
		now, before := rec.Get(name), orig.Get(name)
		if !equal(now, before) {
			c.Attributes[name] = now
			c.Previous[name] = before
		}
	}
	return orNil(c)
}

func skipField(f core.Field) bool {
	// autodate fields change on every write and Outline leaves them out of
	// changesets in practice; password-like hidden fields must never be logged.
	return f.Type() == core.FieldTypeAutodate || f.GetHidden()
}

func orNil(c *Changes) *Changes {
	if len(c.Attributes) == 0 && len(c.Previous) == 0 {
		return nil
	}
	return c
}

func isZero(v any) bool {
	b, _ := json.Marshal(v)
	s := string(b)
	return s == `""` || s == "null" || s == "0" || s == "false" || s == "[]" || s == "{}"
}

func equal(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
