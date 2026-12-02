# Data access spike: stars, pins and reactions

This spike ports Outline's `Star`, `Pin` and `Reaction` models to Go on
PocketBase, with their hooks and audit events, to find out how Outline's
transactions, row locks and `Model.insertEvent` (`server/models/base/Model.ts`)
carry over to SQLite before Documents and Collections are ported.

**Short answer:** they carry over, and more simply than in Postgres, as long as
the server stays one process and every write goes through a transaction. All
three of Outline's locking patterns used by these models (row locks, advisory
locks, savepoints) become "read and write inside `RunInTransaction`". The
costs are that a transaction blocks every other writer in the whole database,
and that a few PocketBase behaviours (cascades run hooks, no silent saves,
relations would rewrite audit rows) need explicit handling.

## What was built

| Path | What it is |
| --- | --- |
| `internal/repo` | `Store` with `InTx`, typed `Star`/`Pin`/`Reaction` repositories, the commands behind `stars.*`, `pins.*` and `comments.add_reaction`/`remove_reaction`, and the model hooks (pin limit, comment reaction summary) |
| `internal/events` | Audit events: written in the same transaction as the change, published in that transaction too (the job queue enqueues there) |
| `internal/reqctx` | Actor, IP and event options on a `context.Context`, replacing `toHookContext` |
| `internal/fractional` | Port of the `fractional-index` npm package used for `index` columns, checked against 800 vectors produced by the JS package |
| `migrations/1764613000_unique_stars_pins_reactions.go` | Unique indexes Postgres never had (see below) |

Policies are stubbed (owner or team checks) and there are no HTTP handlers
yet; the commands are what the handlers will call.

`go test ./internal/...` boots a real PocketBase with Outline's schema per
test and covers:

- create, update and delete of a star with the stored event's actor, team,
  IP and changeset;
- a failure later in the transaction undoing the change and its event, with
  nothing published;
- 30 concurrent stars of the same document leaving one star and one event;
- 12 concurrent pins to one destination leaving exactly 8 (the limit), both
  through the Store and through plain `app.Save` calls that bypass it;
- 20 users reacting concurrently with no lost update in the comment's
  reaction summary, and the summary not bumping `comments.updatedAt`;
- deleting a comment cascading to its reactions without errors or events.

All pass, also under `-race`.

## Transactions without row locks

PocketBase sends every write through `NonconcurrentDB`, a pool with **one**
SQLite connection. `RunInTransaction` takes that connection from `BEGIN` to
`COMMIT`, so a transaction is the only writer in the process while it runs,
and what it reads through its own app cannot change under it. That covers
every lock these models use in Postgres:

| Outline (Postgres) | Go (PocketBase) |
| --- | --- |
| `Star.findByPk(id, { lock: UPDATE })` before update/delete | `Get`, policy check and `Update` inside one `InTx` |
| `Comment.findByPk(id, { lock: NO_KEY_UPDATE })` in Reaction's hooks | read the comment through `e.App`, which is the transaction |
| `pg_advisory_xact_lock("pins:<team>:<collection>")` in `Pin.checkLimit` | count through `e.App` |
| savepoint around the insert in `findOrCreateWithCtx` | not needed: a failed statement does not abort an SQLite transaction, and find-then-create cannot race inside one |

Rules this depends on, which the rest of the port must follow:

1. **Every read that decides a write goes through the transaction's app**
   (`tx.App()`, or `e.App` in a hook). The outer app reads from a separate
   pool and can see data that is already stale.
2. **Every write goes through `Save`/`Delete` or `NonconcurrentDB()`.** A raw
   write through `app.DB()` uses the concurrent pool, becomes a second writer
   and can fail with `SQLITE_BUSY`.
3. **One server process per database.** The guarantee is a Go connection
   pool, not a database lock. A second process (another replica, or a
   collaboration server writing to the file directly) would make
   read-then-write transactions fail with `SQLITE_BUSY` on upgrade. Scale up,
   not out, and have Hocuspocus write through the Go server.
4. **Keep transactions short and free of network calls.** A transaction
   blocks all writers in the database, not just the rows it touches. Outline
   wraps whole API requests in a transaction (`transaction()` middleware), so
   each of the ~187 transaction sites needs checking for S3, HTTP or Redis
   calls before it is ported.

For scale: `BenchmarkUpdateStarParallel` (read, check, update and an audit
event per transaction) runs about 2,300 transactions a second in
this container, with 1 or 8 goroutines competing. That is the ceiling for
audited writes across the whole workspace, not per document.

### Unique indexes Postgres never had

`stars`, `pins` and `reactions` have no unique index in Outline's schema, so
the `UniqueConstraintError` fallback in `findOrCreateWithCtx` never fires for
them, and two concurrent requests can create duplicate stars today. The
single write slot already prevents that in Go; the new migration adds unique
indexes as well so any other writer is held to it. Empty relations are
stored as `''`, which compares equal, so this also stops two home-screen pins
of the same document. Each unique index starts with the columns of an
existing one (`stars_user_id_document_id`, `pins_team_id`,
`reactions_comment_id`), which it replaces. The migration first deletes
duplicates already in the table, keeping the first row of each group.

## Model hooks

Sequelize hooks map onto PocketBase record hooks directly:

| Sequelize | PocketBase |
| --- | --- |
| `@BeforeCreate` / `@BeforeUpdate` | `OnRecordCreate` / `OnRecordUpdate`, code before `e.Next()` |
| `@AfterCreate` / `@AfterDestroy` (inside the transaction) | the same hooks, code after `e.Next()` |
| `afterCommit` | `e.App.TxInfo().OnComplete`, or `OnRecordAfterCreateSuccess` |
| options passed to hooks (`toHookContext`) | `SaveWithContext(ctx, …)`; the hook reads `e.Context` |

What needs care:

- **A save outside a transaction is not a transaction.** Without
  `RunInTransaction`, the hooks after `e.Next()` run after the row is already
  written, as separate writes. `events.Register` binds a handler first on
  every write to the audited collections, which opens a transaction when
  there is none, so writes from the dashboard, the REST API or a cascade are
  still atomic. The test that pins through plain `app.Save` shows it holding.
  Hook order is fixed by `events.PriorityTx` and `events.PriorityAudit`, so
  domain hooks bound at the default priority always run inside both.
- **Cascade deletes run hooks.** Postgres' `ON DELETE CASCADE` runs none, but
  PocketBase deletes referencing records one by one through `app.Delete`, with
  a background context. So cascades write no audit events (no actor, which
  matches Outline), but domain hooks do run, and must handle a parent that is
  already gone. Reaction's hook does; it also keeps the summary right when a
  user's reactions cascade, which Postgres currently leaves stale. Cascading a
  large team delete this way will be slow and may need a bulk path.
- **There is no silent save.** Outline updates `comments.reactions` with
  `silent: true` so `updatedAt` stays put. PocketBase's autodate always bumps
  it, so the summary is written with a plain `UPDATE` and its
  `comments.add_reaction` event is recorded explicitly.

## Audit events

`events.Register` wraps creates, updates and deletes of the given
collections. After the write succeeds it inserts the event through `e.App`,
so the change and its event commit or roll back together. Then it publishes
the event with the same transaction's app: the job queue enqueues it there,
and a publisher that delivers elsewhere waits for the commit with
`events.AfterCommit`. Event names, `modelId`, `documentId` and
`collectionId` (a document or collection is its own), `teamId` (record, then
actor, then the parent document or collection), `actorId`, `ip`, `authType`, the
changeset (from `record.Original()`) and `persist: false` (`SkipPersist`)
follow `insertEvent`.

What to decide before porting more models:

- **Use the events table as an outbox.** Publishing after commit is in
  memory, so a crash between commit and publish drops the message. Outline
  has the same gap with Bull. Done differently: the job queue
  (`internal/jobs`) lives in the same SQLite database, and `Publisher.Publish`
  now runs inside the change's transaction, so the queue adds one job per
  processor in that transaction. Nothing is lost, `persist: false` events
  included.
- **Post-commit errors leak into the result.** PocketBase joins errors from
  `OnComplete` callbacks into the error `RunInTransaction` returns, even
  though the data committed. A callback registered with `events.AfterCommit`
  should log rather than fail for that reason; the same goes for any
  `AfterCreateSuccess` hook.
- **Relations would rewrite audit rows.** PocketBase clears a non-cascading
  relation when its target is deleted, so with `events.actorId`, `userId`,
  `teamId` and `outlineCollectionId` as relations, deleting a user blanked
  `actorId` and `userId` on their events (checked with a test). Postgres
  refuses the delete instead. Since #1's e7b2ef9 the four fields are plain
  uuid text, so the audit log keeps them.

## Is the repository interface worth it?

The typed structs are: they keep `GetString("outlineCollectionId")` and `''`
versus `NULL` out of handlers. The interfaces less so. A test app with the
full schema boots in about 0.2 seconds, so tests run against real PocketBase
rather than mocks, and there is no second implementation in sight. Keep the
typed repositories and `Store.InTx`; drop the interfaces if nothing else
implements them by the time Documents are ported.

## Suggested next steps

1. Call `events.Register` for every collection from `main.go` (stars, pins
   and reactions are registered there, publishing to the job queue).
2. ~~Replace in-memory publishing with an outbox worker over `events`.~~
   Done by `jobs.Queue.Publish`.
3. Port `Comment` next (it has row locks and paranoid deletes) before
   `Document`, whose `state` column and collaboration server raise the
   single-process question for real.
