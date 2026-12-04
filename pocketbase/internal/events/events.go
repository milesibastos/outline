// Package events writes Outline's audit events for record changes and
// publishes them in the change's transaction.
//
// In Outline, Model.insertEvent (server/models/base/Model.ts) runs in the
// AfterCreate/AfterUpdate/AfterDestroy hooks, inside the caller's
// transaction, and Event's AfterSave hook queues the event for processors
// after the commit. Here the same two steps are PocketBase record hooks:
//
//  1. OnRecordCreate/Update/Delete wrap the write. After the write succeeds
//     the event row is inserted with e.App, which is the transaction's app,
//     so the change and its event commit or roll back together.
//  2. The event is published with the same transaction's app. The job
//     queue (internal/jobs) queues it in the same database, so it commits or
//     rolls back with the change and a crash right after the commit cannot
//     lose it, a gap Outline has between Postgres and Bull. A publisher
//     that delivers elsewhere defers the delivery with AfterCommit.
//
// Register also makes sure every write to the audited collections runs in a
// transaction, as the two steps above depend on it.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"

	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Collection is the name of the audit log collection.
const Collection = "events"

// Hook priorities on audited collections. Lower runs first and wraps the
// rest, so the transaction wraps the audit hook, which wraps domain hooks
// bound at the default priority (0): a domain hook's error fails the write
// before its event is written.
const (
	PriorityTx    = -100
	PriorityAudit = -50
)

// Changes is the changeset stored on an event: the changed fields' new
// values and their previous values.
type Changes struct {
	Attributes map[string]any `json:"attributes"`
	Previous   map[string]any `json:"previous"`
}

// Has reports whether the changeset lists field, on a nil one too.
func (c *Changes) Has(field string) bool {
	if c == nil {
		return false
	}
	_, ok := c.Attributes[field]
	return ok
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

// Publisher receives events. It stands in for Outline's Bull queue
// (globalEventQueue). Publish is called inside the change's transaction,
// with its app, and an error fails the change. Work that must wait for the
// commit goes through AfterCommit: errors from post-commit callbacks are
// joined into the transaction's result even though the data is committed.
type Publisher interface {
	Publish(app core.App, e Event) error
}

// namespaces are the models whose eventNamespace is not their table name.
var namespaces = map[string]string{
	"apiKeys":                   "api_keys",
	"file_operations":           "fileOperations",
	"group_users":               "groups",
	"oauth_authentications":     "oauthAuthentications",
	"oauth_authorization_codes": "oauthAuthorizationCodes",
	"oauth_clients":             "oauthClients",
	"user_passkeys":             "passkeys",
	"webhook_subscriptions":     "webhookSubscriptions",
}

// modelIDs are the models whose events carry another field as modelId
// (their modelId getter): group memberships are events of their group.
var modelIDs = map[string]string{
	"group_permissions": "groupId",
	"group_users":       "groupId",
}

// Register runs every create, update and delete of records in the given
// collections in a transaction, and audits the ones whose context carries
// event options. Register each collection once: a second registration would
// audit every write twice, so it panics. It also panics without collections,
// as hooks bound without tags would audit every collection in the app.
func Register(app core.App, pub Publisher, collections ...string) {
	if len(collections) == 0 {
		panic("events: Register needs at least one collection")
	}
	for _, c := range collections {
		key := "outlineEventsRegistered:" + c
		if app.Store().Has(key) {
			panic("events: " + c + " is already registered")
		}
		app.Store().Set(key, true)
	}
	for _, bind := range []func(...string) *hook.TaggedHook[*core.RecordEvent]{
		app.OnRecordCreate, app.OnRecordUpdate, app.OnRecordDelete,
	} {
		bind(collections...).Bind(&hook.Handler[*core.RecordEvent]{Func: ensureTx, Priority: PriorityTx})
	}

	audit := func(name string, diff func(rec, orig *core.Record) *Changes) func(*core.RecordEvent) error {
		return func(e *core.RecordEvent) error {
			if _, ok := reqctx.EventFrom(e.App.Context()); !ok {
				return e.Next()
			}

			// The write refreshes the record's original, so keep a copy and
			// diff after the hooks inside this one have changed the record,
			// as Outline's changeset is taken after BeforeCreate/BeforeUpdate.
			orig := e.Record.Original()
			if err := e.Next(); err != nil {
				return err
			}
			var changes *Changes
			if diff != nil {
				changes = diff(e.Record, orig)
			}
			return Record(e.App.Context(), e.App, pub, e.Record, name, changes)
		}
	}
	app.OnRecordCreate(collections...).Bind(&hook.Handler[*core.RecordEvent]{Func: audit("create", createChanges), Priority: PriorityAudit})
	app.OnRecordUpdate(collections...).Bind(&hook.Handler[*core.RecordEvent]{Func: audit("update", updateChanges), Priority: PriorityAudit})
	app.OnRecordDelete(collections...).Bind(&hook.Handler[*core.RecordEvent]{Func: audit("delete", nil), Priority: PriorityAudit})
}

// Record writes and publishes an event for a change to rec. Register calls it
// for record saves; call it directly for a change made another way, such as a
// raw update. It does nothing when ctx carries no event options.
func Record(ctx context.Context, app core.App, pub Publisher, rec *core.Record, name string, changes *Changes) error {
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
	namespace := rec.Collection().Name
	if ns, ok := namespaces[namespace]; ok {
		namespace = ns
	}

	// Templates share the documents table but are Outline's Template model.
	template := namespace == "documents" && rec.GetBool("template")
	if template {
		namespace = "templates"
	}
	if opts.Namespace != "" {
		namespace = opts.Namespace
	}

	ev := Event{
		Name:         namespace + "." + name,
		ModelID:      rec.Id,
		CollectionID: rec.GetString("outlineCollectionId"),
		DocumentID:   rec.GetString("documentId"),
		UserID:       opts.UserID,
		TeamID:       rec.GetString("teamId"),
		ActorID:      actor.UserID,
		AuthType:     actor.AuthType,
		IP:           reqctx.NormalizeIP(actor.IP),
		Changes:      changes,
		Data:         opts.Data,
		CreatedAt:    time.Now().UTC(),
	}

	if field, ok := modelIDs[rec.Collection().Name]; ok {
		ev.ModelID = rec.GetString(field)
	}

	// Like insertEvent, a document, collection or team is its own parent.
	// This depends on the model, not on the event's namespace: a membership
	// event is named collections.add_user but its parent is its collection.
	switch rec.Collection().Name {
	case "documents":
		if !template {
			ev.DocumentID = rec.Id
		}
	case "collections":
		ev.CollectionID = rec.Id
	case "teams":
		ev.TeamID = rec.Id
	case "users":
		// A user's event is about the user.
		if ev.UserID == "" {
			ev.UserID = rec.Id
		}
	}
	if ev.UserID == "" {
		ev.UserID = rec.GetString("userId")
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

		// The ids come from a record that was just validated and from the
		// authenticated actor, so skip validation and its relation lookups.
		// The context has no event options, or the event would audit itself.
		if err := app.WithContext(reqctx.WithoutEvent(ctx)).SaveNoValidate(row); err != nil {
			return fmt.Errorf("events: insert %s: %w", ev.Name, err)
		}
		ev.ID = row.Id
		ev.CreatedAt = row.GetDateTime("createdAt").Time()
	}

	return pub.Publish(app, ev)
}

// ensureTx runs the rest of the hook chain, and the write, in a transaction
// when the caller did not start one (the dashboard, the REST API, a plain
// app.Save). Hooks run after it see the transaction as e.App. Inside a
// transaction RunInTransaction joins it.
func ensureTx(e *core.RecordEvent) error {
	original := e.App
	defer func() { e.App = original }()
	return e.App.RunInTransaction(func(txApp core.App) error {
		e.App = txApp
		return e.Next()
	})
}

// AfterCommit runs fn once the app's transaction commits, or at once when the
// app is not in a transaction. Nested RunInTransaction calls reuse the outer
// transaction, so fn always waits for the outermost commit.
func AfterCommit(app core.App, fn func()) {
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

// parentTeam reads only the teamId of the parent document or collection.
func parentTeam(app core.App, documentID, collectionID string) string {
	var table, id string
	switch {
	case documentID != "":
		table, id = "documents", documentID
	case collectionID != "":
		table, id = "collections", collectionID
	default:
		return ""
	}
	var teamID string
	_ = app.DB().Select("teamId").From(table).Where(dbx.HashExp{"id": id}).Row(&teamID)
	return teamID
}

// createChanges lists the fields a new record was created with. Like
// Outline's, it leaves out the generated id.
func createChanges(rec, _ *core.Record) *Changes {
	c := &Changes{Attributes: map[string]any{}, Previous: map[string]any{}}
	for _, f := range rec.Collection().Fields {
		if skipField(rec, f) || f.GetName() == core.FieldNameId {
			continue
		}
		if v := rec.Get(f.GetName()); !isZero(v) {
			c.Attributes[f.GetName()] = v
		}
	}
	return orNil(c)
}

// updateChanges lists the fields that differ from the record's original.
func updateChanges(rec, orig *core.Record) *Changes {
	c := &Changes{Attributes: map[string]any{}, Previous: map[string]any{}}
	for _, f := range rec.Collection().Fields {
		if skipField(rec, f) {
			continue
		}
		name := f.GetName()
		now, before := rec.Get(name), orig.Get(name)
		if equal(now, before) {
			continue
		}
		if _, isJSON := f.(*core.JSONField); isJSON {
			if a, b, ok := objects(records.JSON(rec, name), records.JSON(orig, name)); ok {
				a, b = changedKeys(a, b)

				// Equal objects stored with another key order: Sequelize
				// compares them deeply and lists no change.
				if len(a) == 0 && len(b) == 0 {
					continue
				}
				now, before = a, b
			}
		}
		c.Attributes[name] = now
		c.Previous[name] = before
	}
	return orNil(c)
}

// objects decodes two stored JSON field values that are both objects, as
// Outline's changeset compares only objects key by key.
func objects(x, y json.RawMessage) (map[string]any, map[string]any, bool) {
	var a, b map[string]any
	if json.Unmarshal(x, &a) != nil || a == nil || json.Unmarshal(y, &b) != nil || b == nil {
		return nil, nil, false
	}
	return a, b, true
}

// changedKeys keeps the keys whose values differ between objects a and b:
// as in Outline's changeset, a changed object field lists only the keys
// that changed, on both sides.
func changedKeys(a, b map[string]any) (map[string]any, map[string]any) {
	for k, v := range a {
		if w, ok := b[k]; ok && reflect.DeepEqual(v, w) {
			delete(a, k)
			delete(b, k)
		}
	}
	return a, b
}

// skippedChanges are the fields Outline marks @SkipChangeset, by
// collection: a document's content, its derived text and Y.js state are
// large and change with every edit, so events leave them out. A user's
// jwtSecret is a BLOB column, which Outline's changesets also leave out:
// it signs email sign-in and email change tokens and derives the account
// deletion code, so it must never be logged. A webhook subscription's
// signing secret is an encrypted BLOB column too. A view's count changes
// with every visit, and a user's or workspace's last activity with its
// requests. A passkey's public key is a BLOB column, and UserPasskey
// skips it with its signature counter and last use.
var skippedChanges = map[string][]string{
	"documents": {"summary", "text", "content", "state", "stateGeneration", "popularityScore"},
	"comments":  {"data"},
	"views":     {"count"},
	"users": {
		"jwtSecret", "lastActiveAt", "lastActiveIp", "lastSignedInAt", "lastSignedInIp",
		"lastSigninEmailSentAt",
	},
	"teams":                 {"lastActiveAt"},
	"webhook_subscriptions": {"secret"},
	"oauth_clients":         {"lastActiveAt", "metadataExpiresAt"},
	"oauth_authentications": {"grantId", "lastActiveAt"},
	"user_passkeys":         {"credentialPublicKey", "counter", "lastActiveAt"},
}

func skipField(rec *core.Record, f core.Field) bool {
	// autodate fields change on every write and Outline leaves them out of
	// changesets in practice; password-like hidden fields must never be logged.
	return f.Type() == core.FieldTypeAutodate || f.GetHidden() ||
		slices.Contains(skippedChanges[rec.Collection().Name], f.GetName())
}

func orNil(c *Changes) *Changes {
	if len(c.Attributes) == 0 {
		return nil
	}
	return c
}

// isZero and equal compare through JSON, which is how the values are stored:
// PocketBase has no exported emptiness or equality check that treats
// types.DateTime and JSON fields this way.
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
