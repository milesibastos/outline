// Package repo is a typed data-access layer for Outline's stars, pins and
// reactions on PocketBase, and the commands the API calls on them.
//
// A Store is bound either to the app or to one transaction's app. Every
// command runs in Store.InTx, so that what it reads, what it writes, what the
// record hooks write and the audit events all commit together.
//
// There are no row locks. PocketBase sends every write through a single
// SQLite connection (NonconcurrentDB has one open connection), so a
// transaction started with RunInTransaction holds the only write slot from
// BEGIN to COMMIT, and its reads (made through the transaction's app) cannot
// be invalidated by another writer in this process. That is what Outline's
// `lock: UPDATE`, `NO_KEY_UPDATE` and pg_advisory_xact_lock buy in Postgres.
package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

var (
	// ErrNotFound is returned when a record does not exist.
	ErrNotFound = errors.New("not found")
	// ErrForbidden is returned when the actor may not change a record.
	ErrForbidden = errors.New("forbidden")
)

// Page selects a slice of a list.
type Page struct {
	Offset int
	Limit  int
}

// Store gives access to the repositories through one app, which is either
// the main app or a transaction's app.
type Store struct {
	app core.App
	pub events.Publisher
}

// New returns a store on the app. pub receives audit events after commit.
func New(app core.App, pub events.Publisher) *Store {
	return &Store{app: app, pub: pub}
}

// App returns the app the store reads and writes through.
func (s *Store) App() core.App { return s.app }

// InTx runs fn with a store bound to a transaction. When the store is
// already in a transaction, fn joins it.
func (s *Store) InTx(fn func(tx *Store) error) error {
	return s.app.RunInTransaction(func(txApp core.App) error {
		return fn(&Store{app: txApp, pub: s.pub})
	})
}

// Stars returns the star repository.
func (s *Store) Stars() StarRepository { return &starRepo{app: s.app} }

// Pins returns the pin repository.
func (s *Store) Pins() PinRepository { return &pinRepo{app: s.app} }

// Reactions returns the reaction repository.
func (s *Store) Reactions() ReactionRepository { return &reactionRepo{app: s.app} }

// audited marks writes made with ctx to be audited, like Outline's
// `*WithCtx` methods. It keeps options a caller already set.
func audited(ctx context.Context) context.Context {
	if _, ok := reqctx.EventFrom(ctx); ok {
		return ctx
	}
	return reqctx.WithEvent(ctx, reqctx.EventOptions{})
}

func isNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func notFound(name, id string, err error) error {
	if isNoRows(err) {
		return fmt.Errorf("%s %s: %w", name, id, ErrNotFound)
	}
	return err
}

func newRecord(app core.App, collection string) (*core.Record, error) {
	c, err := app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return nil, err
	}
	return core.NewRecord(c), nil
}
