package repo

import (
	"encoding/json"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"

	"github.com/milesibastos/outline/pocketbase/internal/events"
)

// Collections are the collections this package owns.
var Collections = []string{"stars", "pins", "reactions"}

// RegisterHooks binds the record hooks for stars, pins and reactions: the
// audit events, Pin's limit and Reaction's comment summary. pub receives
// audit events after commit.
func RegisterHooks(app core.App, pub events.Publisher) {
	// Outermost: run every write, and every hook below, in one transaction,
	// also when a write does not come through a Store (the dashboard, the
	// REST API, a cascade delete).
	for _, bind := range []func(...string) *hook.TaggedHook[*core.RecordEvent]{
		app.OnRecordCreate, app.OnRecordUpdate, app.OnRecordDelete,
	} {
		bind(Collections...).Bind(&hook.Handler[*core.RecordEvent]{Func: ensureTx, Priority: -100})
	}

	events.Register(app, pub, Collections...)

	app.OnRecordCreate("pins").BindFunc(checkPinLimit)

	app.OnRecordCreate("reactions").BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return updateCommentCache(e, pub, true)
	})
	app.OnRecordDelete("reactions").BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return updateCommentCache(e, pub, false)
	})
}

// ensureTx runs the rest of the hook chain, and the write, in a transaction
// when the caller did not start one. Hooks run after it see the transaction
// as e.App.
func ensureTx(e *core.RecordEvent) error {
	if e.App.IsTransactional() {
		return e.Next()
	}
	original := e.App
	defer func() { e.App = original }()
	return e.App.RunInTransaction(func(txApp core.App) error {
		e.App = txApp
		return e.Next()
	})
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
