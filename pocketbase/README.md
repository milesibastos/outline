# Outline on PocketBase (Go)

The Go rewrite of Outline's server, built on [PocketBase](https://pocketbase.io)
(v0.40). It is a work in progress: today it carries Outline's schema as
PocketBase collections. The API, sign-in, file storage, search and
collaboration follow.

```sh
go run . serve          # http://127.0.0.1:8090/_/
go test ./...
```

## Layout

- `main.go`: the PocketBase app.
- `migrations/`: Go migrations. `1764612000_outline_schema.go` imports
  `outline_collections.json`, which holds all 44 Outline tables.
  `1764612100_outline_search.go` adds the SQLite FTS5 search indexes.
- `cmd/schemagen/`: generates `outline_collections.json` from a Postgres
  database migrated with Outline's Sequelize migrations.
- `internal/repo`, `internal/events`, `internal/reqctx`,
  `internal/fractional`: data access for stars, pins and reactions, with
  their hooks and audit events. See
  [Data access spike](#data-access-spike-stars-pins-and-reactions).

## Regenerating the collections

Migrate a Postgres database with `yarn sequelize db:migrate`, then:

```sh
go run ./cmd/schemagen -dsn postgres://user@localhost/outline > migrations/outline_collections.json
```

Once the schema starts changing on the Go side, new changes go in new
migrations instead.

## How the schema is mapped

| Postgres | PocketBase |
| --- | --- |
| table | base collection, same name (`users` replaces PocketBase's starter auth collection) |
| `id uuid` | `id` text field holding a uuid; new ids are random v4 uuids |
| uuid with a single-column foreign key | `relation` field, `cascadeDelete` when the key is `ON DELETE CASCADE`, required when `NOT NULL`; plain uuid `text` in `events`, so the audit log survives deletions |
| other uuid | `text`, max 36 |
| `varchar(n)` / `text` | `text`, max `n` / 100MB |
| `jsonb`, `json`, arrays | `json`, max 50MB |
| `bytea` (`documents.state`, encrypted secrets, passkey keys) | `text`, base64 encoded |
| enum | `select` with the enum's values |
| `createdAt` / `updatedAt` | `autodate` |
| other timestamps, `date` | `date` |
| integers / floats | `number` (integers with `onlyInt`) |
| boolean | `bool` |
| `tsvector` | dropped; FTS5 tables kept up to date by triggers (see [Search](#search)) |
| composite primary key (`group_users`) | generated `id` plus a unique index on the old key |

Collection and field ids are derived from names, so regenerating is stable.

### Things that behave differently

- **`collectionId` is renamed `outlineCollectionId`**, because PocketBase
  reserves `collectionId` on every record. It affects 15 collections.
- **Empty means `''`, not `NULL`.** PocketBase stores empty text, dates and
  relations as `''`, so `"deletedAt" IS NULL` becomes `"deletedAt" = ''`.
  Unique indexes skip rows where a nullable column is empty, matching
  Postgres, where NULLs never collide.
- **`NOT NULL` is only enforced on relations.** PocketBase's `required` on a
  text, number or bool means non-empty, non-zero or true.
- **All API rules are locked** (superusers only). Outline's permission
  policies will be enforced in Go handlers, not through PocketBase's API.
- **GIN indexes are dropped**: `teams.previousSubdomains` and
  `documents.ownerIds` have no replacement yet. The search vectors and the
  trigram index on titles are replaced by FTS5 tables, below.

## Search

`1764612100_outline_search.go` replaces Postgres full-text search (the
`searchVector` columns, their triggers and GIN indexes, and the trigram index
on `documents.title`) with [SQLite FTS5](https://sqlite.org/fts5.html).

| Postgres | SQLite |
| --- | --- |
| `documents."searchVector"`: title (A), `previousTitles` joined with `' , '` (C), first 1,000,000 characters of `text` (D) | `_documents_fts(title, previousTitles, text)` |
| `collections."searchVector"`: name (A), description (C) | `_collections_fts(name, description)` |
| `to_tsvector('english', …)` | `tokenize='porter unicode61 remove_diacritics 2'` (Porter stemming, accents folded) |
| `ts_rank(...)` with weights A=1, C=0.2, D=0.1 | `bm25(_documents_fts, 10.0, 2.0, 1.0)` and `bm25(_collections_fts, 10.0, 2.0)`; lower is better, so `ORDER BY` ascending |
| `ts_headline(...)` | `snippet()` / `highlight()` |
| `documents_title_idx` (`gin_trgm_ops`) for `title ILIKE '%x%'` | `_documents_title_trgm(title)` with `tokenize='trigram'`, used by `LIKE`/`GLOB` with 3+ characters |
| `documents_tsvectorupdate` / `atlases_tsvectorupdate` triggers | insert, delete and update triggers per FTS5 table; updates reindex only when an indexed column's value changes |

How it fits together, for each searched table:

- `_<table>_search_ids (rid INTEGER PRIMARY KEY, id TEXT UNIQUE)` gives each
  record a stable integer rowid. FTS5 needs integer rowids, and the implicit
  rowids of PocketBase's tables (text primary key) can change on `VACUUM`.
- `_<table>_search` is a view over that map and the table that shapes the
  indexed text. The FTS5 tables use it as external content, so the text is
  not stored twice and `snippet()` can read it back.
- Triggers on the table keep the map and the FTS5 tables in step. They read
  the indexed text from the view, which is its only definition: BEFORE
  triggers remove the old entry while the row still holds it, AFTER
  triggers add the new one. Postgres indexed every row, deleted and archived
  ones included; so does this, and queries filter on `deletedAt`,
  `archivedAt` and so on as before.

A document search looks like this:

```sql
SELECT d.*, snippet(_documents_fts, 2, '<b>', '</b>', '…', 20) AS context
FROM _documents_fts f
JOIN _documents_search_ids m ON m.rid = f.rowid
JOIN documents d ON d.id = m.id
WHERE _documents_fts MATCH {:query}
  AND d.teamId = {:teamId} AND d.deletedAt = ''
ORDER BY bm25(_documents_fts, 10.0, 2.0, 1.0)
```

Differences to handle in the Go search provider:

- **Query syntax.** `to_tsquery` and FTS5 `MATCH` differ (`&`/`|`/`!` versus
  `AND`/`OR`/`NOT`, `:*` versus `*`, `<->` versus `"phrase"`). The provider
  builds MATCH strings from user input and must quote each term, as bare
  FTS5 syntax errors on input like `foo-bar` or `"`.
- **Stop words.** Postgres's `english` configuration drops stop words; FTS5
  indexes every word. Searches for "the" match more, and ranking discounts
  common words through bm25 instead.
- **Stemming.** Porter (FTS5) and Snowball (Postgres) stem a few words
  differently.
- **Popularity boost.** Multiply as before. bm25 is negative, so
  `bm25(...) * (1 + 0.25 * ln(1 + popularityScore))` still sorts best first
  in ascending order.
- **Column filters.** `title:foo` or `{title previousTitles}:foo` restrict a
  term to columns, as setweight labels could.

Constraints this puts on later migrations:

- SQLite refuses to drop a column that a trigger or view uses, so dropping
  `title`, `text` or `previousTitles` from documents, or `name` or
  `description` from collections, needs this migration's objects dropped and
  recreated first. Renames are fine: SQLite rewrites the triggers and views.
- To change what is indexed, add a migration that drops and recreates the
  objects (`downSQL` then `upSQL` in `1764612100_outline_search.go`); the
  last statements rebuild the index from existing rows.
- If an index is ever suspected to be out of step, rebuild it with
  `INSERT INTO _documents_fts(_documents_fts) VALUES ('rebuild')`, and
  check with `INSERT INTO _documents_fts(_documents_fts, rank) VALUES ('integrity-check', 1)`.

## Sign-in

`internal/auth` signs people in through PocketBase while Outline's workspace
rules stay in Go code ported from `accountProvisioner.ts`.

- **Identity is PocketBase's.** The `accounts` auth collection (migration
  `1764700000_accounts.go`) holds one record per person with a unique email.
  Provider identities are linked in PocketBase's `_externalAuths`, and the
  OAuth2 providers are configured on the collection, in the dashboard or from
  the Node server's variables (`GOOGLE_CLIENT_ID`, `OIDC_CLIENT_ID`,
  `OIDC_AUTH_URI`, ...), which are saved there at startup.
- **Workspaces stay Outline's.** `users` remains one record per workspace and
  points at its account with `users.accountId`, since an auth collection
  cannot hold the same email twice. Which workspace a sign-in belongs to,
  allowed domains, invites, roles and disabled providers are checked in
  `Provision`, which also keeps `authentication_providers` and
  `user_authentications` as the Node server does.
- **The session is a PocketBase token.** After sign-in the `accessToken`
  cookie holds the account's PocketBase auth token with a `teamId` claim, so a
  session only opens the workspace it was issued for. Signing out rotates the
  account's token key. `auth.RequireUser` is the middleware for API routes,
  and `auth.CurrentUser` returns the workspace user and workspace.
- PocketBase's own OAuth2 endpoint is closed for `accounts`, so nothing skips
  the workspace rules.

Routes keep the Node server's URLs: `GET /auth/{google,oidc}`,
`GET /auth/{provider}.callback`, `POST /api/auth.config`, `POST
/api/auth.info` (minimal for now) and `POST /api/auth.delete`.

## Data access spike: stars, pins and reactions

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

### What was built

| Path | What it is |
| --- | --- |
| `internal/repo` | `Store` with `InTx`, typed `Star`/`Pin`/`Reaction` repositories, the commands behind `stars.*`, `pins.*` and `comments.add_reaction`/`remove_reaction`, and the model hooks (pin limit, comment reaction summary) |
| `internal/events` | Audit events: written in the same transaction as the change, published after commit |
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

### Transactions without row locks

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

#### Unique indexes Postgres never had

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

### Model hooks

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

### Audit events

`events.Register` wraps creates, updates and deletes of the given
collections. After the write succeeds it inserts the event through `e.App`,
so the change and its event commit or roll back together. Then it registers
publishing with the transaction's `OnComplete`, which only publishes when the
transaction committed. Event names, `modelId`, `documentId` and
`collectionId` (a document or collection is its own), `teamId` (record, then
actor, then the parent document or collection), `actorId`, `ip`, `authType`, the
changeset (from `record.Original()`) and `persist: false` (`SkipPersist`)
follow `insertEvent`.

What to decide before porting more models:

- **Use the events table as an outbox.** Publishing after commit is in
  memory, so a crash between commit and publish drops the message. Outline
  has the same gap with Bull. In Go there is no Redis yet, so a worker that
  reads new rows from `events` is simpler and loses nothing; `persist: false`
  events would need a small outbox table of their own.
- **Post-commit errors leak into the result.** PocketBase joins errors from
  `OnComplete` callbacks into the error `RunInTransaction` returns, even
  though the data committed. `Publisher.Publish` returns no error for that
  reason; the same goes for any `AfterCreateSuccess` hook.
- **Relations would rewrite audit rows.** PocketBase clears a non-cascading
  relation when its target is deleted, so with `events.actorId`, `userId`,
  `teamId` and `outlineCollectionId` as relations, deleting a user blanked
  `actorId` and `userId` on their events (checked with a test). Postgres
  refuses the delete instead. Since #1's e7b2ef9 the four fields are plain
  uuid text, so the audit log keeps them.

### Is the repository interface worth it?

The typed structs are: they keep `GetString("outlineCollectionId")` and `''`
versus `NULL` out of handlers. The interfaces less so. A test app with the
full schema boots in about 0.2 seconds, so tests run against real PocketBase
rather than mocks, and there is no second implementation in sight. Keep the
typed repositories and `Store.InTx`; drop the interfaces if nothing else
implements them by the time Documents are ported.

### Suggested next steps

1. Call `events.Register` for every collection from `main.go` (nothing
   outside the tests registers these hooks yet).
2. Replace in-memory publishing with an outbox worker over `events`.
3. Port `Comment` next (it has row locks and paranoid deletes) before
   `Document`, whose `state` column and collaboration server raise the
   single-process question for real.
