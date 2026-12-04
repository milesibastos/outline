package repo

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
)

// collections are the collections this package owns.
var collections = []string{"stars", "pins", "reactions"}

// RegisterHooks binds the record hooks for stars, pins and reactions: a
// transaction around every write and the audit events (events.Register),
// Pin's limit and Reaction's comment summary. pub receives audit events
// inside the write's transaction.
func RegisterHooks(app core.App, pub events.Publisher) {
	events.Register(app, pub, collections...)

	app.OnRecordCreate("pins").BindFunc(checkPinLimit)
	app.OnRecordCreate("reactions").BindFunc(reactionHook(pub, true))
	app.OnRecordDelete("reactions").BindFunc(reactionHook(pub, false))
}

// reactionHook keeps the comment's reaction summary up to date after a
// reaction is added or removed.
func reactionHook(pub events.Publisher, add bool) func(*core.RecordEvent) error {
	return func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return updateCommentCache(e, pub, add)
	}
}
