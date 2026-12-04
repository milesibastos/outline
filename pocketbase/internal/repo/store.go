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

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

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
}

// New returns a store on the app. The app needs RegisterHooks.
func New(app core.App) *Store {
	return &Store{app: app}
}

// InTx runs fn with a store bound to a transaction. When the store is
// already in a transaction, fn joins it.
func (s *Store) InTx(fn func(tx *Store) error) error {
	return s.app.RunInTransaction(func(txApp core.App) error {
		return fn(&Store{app: txApp})
	})
}

// Stars returns the star repository.
func (s *Store) Stars() StarRepository { return &starRepo{app: s.app} }

// Pins returns the pin repository.
func (s *Store) Pins() PinRepository { return &pinRepo{app: s.app} }

// Reactions returns the reaction repository.
func (s *Store) Reactions() ReactionRepository { return &reactionRepo{app: s.app} }

// audited marks writes made with ctx to be audited, like Outline's
// `*WithCtx` methods. It keeps options a caller already set, and a caller's
// reqctx.WithoutEvent.
func audited(ctx context.Context) context.Context {
	if _, ok := reqctx.EventFrom(ctx); ok || reqctx.EventDisabled(ctx) {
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

// findOrCreate returns the first record of the collection matching filter,
// or saves a new one that fill sets up. fill runs only when creating.
func findOrCreate(ctx context.Context, app core.App, collection, filter string, params dbx.Params, fill func(*core.Record) error) (*core.Record, error) {
	rec, err := app.FindFirstRecordByFilter(collection, filter, params)
	if err == nil || !isNoRows(err) {
		return rec, err
	}
	c, err := app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return nil, err
	}
	rec = core.NewRecord(c)
	if err := fill(rec); err != nil {
		return nil, err
	}
	if err := app.WithContext(ctx).Save(rec); err != nil {
		return nil, err
	}
	return rec, nil
}

// load returns the record behind a value read from a repository, fetching
// it only when the value was not read through one.
func load(app core.App, rec *core.Record, collection, id string) (*core.Record, error) {
	if rec != nil && rec.Id == id {
		return rec, nil
	}
	rec, err := app.FindRecordById(collection, id)
	if err != nil {
		return nil, notFound(collection, id, err)
	}
	return rec, nil
}

// indexLast sorts records without an index after the others, where Postgres
// puts Outline's NULL indexes; SQLite would sort the empty string first.
const indexLast = "[[index]] = '' ASC"

// EdgeIndex returns the index of the first record of the collection in the
// given sort, or "" when there is none. Records without an index are left
// out, as Postgres sorts Outline's NULL indexes after every other.
func EdgeIndex(app core.App, collection string, where dbx.HashExp, orderBy ...string) (string, error) {
	var index string
	err := app.RecordQuery(collection).Select("index").AndWhere(where).
		AndWhere(dbx.Not(dbx.HashExp{"index": ""})).
		OrderBy(orderBy...).Limit(1).Row(&index)
	if isNoRows(err) {
		return "", nil
	}
	return index, err
}

func mapRecords[T any](recs []*core.Record, conv func(*core.Record) *T) []*T {
	out := make([]*T, len(recs))
	for i, rec := range recs {
		out[i] = conv(rec)
	}
	return out
}
