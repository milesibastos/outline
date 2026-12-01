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
- `internal/api/`: Outline's API error ids and response envelope, shared by
  ported endpoints (`api.Envelope()` middleware, `api.OK`).
- `internal/files/`: file storage and the `attachments.*` / `files.*`
  endpoints (see [File storage](#file-storage)).
- `cmd/schemagen/`: generates `outline_collections.json` from a Postgres
  database migrated with Outline's Sequelize migrations.
- `internal/repo`, `internal/events`, `internal/reqctx`,
  `internal/fractional`: data access for stars, pins and reactions, with
  their hooks and audit events. See `docs/data-access-spike.md`.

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

## File storage

`internal/files` ports `server/storage/files` and the attachment routes.
Files live in PocketBase's filesystem under their Outline storage key
(`uploads/<userId>/<attachmentId>/<name>`), so PocketBase's storage settings
decide between the local disk (`pb_data/storage`) and S3; there is no
separate Local and S3 implementation. Attachment metadata stays in the
`attachments` collection.

Endpoints keep the Node server's request and response shapes, so the web
client's upload flow works unchanged: `attachments.create` returns a signed
form for `files.create` (`mode: "post"`), and downloads go through
`attachments.redirect` to a signed `files.get` URL. Also ported:
`attachments.list`, `attachments.delete` (removes the file too), Range
requests, the per-preset size limits, content types and ACLs, and the hourly
cleanup of expired import uploads. Errors use Outline's
`{ok, error, status, message}` envelope through `internal/api`.

| Variable | Meaning |
| --- | --- |
| `SECRET_KEY` | Signs upload and download URLs. Same key and format as the Node server, so URLs signed by one verify on the other. |
| `URL` | Public origin for signed URLs. |
| `FILE_STORAGE_PREFIX` | Folder for Outline's files inside PocketBase storage (default `outline`). Set it to empty when PocketBase's S3 settings point at a bucket Outline already filled. |
| `FILE_STORAGE_UPLOAD_MAX_SIZE`, `FILE_STORAGE_IMPORT_MAX_SIZE`, `FILE_STORAGE_WORKSPACE_IMPORT_MAX_SIZE` | Size limits, with the Node server's fallbacks. |
| `AWS_S3_ACL` | ACL of non-avatar attachments (default `private`). |

File names in new keys are capped at 234 bytes rather than the Node server's
255, so that PocketBase's local storage, which writes through a temporary
`<name>.<hex>.tmp` file, can store them. Only `public-read` attachments are
served without authorization; any other ACL is treated as private.

Requests are attributed to the workspace user of the Outline session from
`internal/auth`, read by `auth.OptionalUser` so signed and public downloads
still work without one (override with `files.Config.ResolveActor`).

Not ported yet:

- **Document permissions.** Attaching to a document only checks that the
  document is in the actor's workspace and not deleted or archived
  (`files.Config.CanUpdateDocument`), not collection memberships.
- **`attachments.createFromUrl`**, presigned PUT uploads, and audit events
  for attachment changes.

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
