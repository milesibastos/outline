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
| uuid with a single-column foreign key | `relation` field, `cascadeDelete` when the key is `ON DELETE CASCADE`, required when `NOT NULL` |
| other uuid | `text`, max 36 |
| `varchar(n)` / `text` | `text`, max `n` / 100MB |
| `jsonb`, `json`, arrays | `json`, max 50MB |
| `bytea` (`documents.state`, encrypted secrets, passkey keys) | `text`, base64 encoded |
| enum | `select` with the enum's values |
| `createdAt` / `updatedAt` | `autodate` |
| other timestamps, `date` | `date` |
| integers / floats | `number` (integers with `onlyInt`) |
| boolean | `bool` |
| `tsvector` | dropped, as search moves to SQLite FTS5 |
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
- **GIN indexes are dropped**: the trigram index on titles, the search
  vectors, `teams.previousSubdomains` and `documents.ownerIds`.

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

Not ported yet:

- **Sign-in.** Requests are attributed through `files.Config.ResolveActor`.
  The default reads PocketBase's request auth when it is a record of a
  `users` auth collection, which Outline's users are not yet, so until
  sign-in lands only signed uploads and downloads and public files work.
- **Document permissions.** Attaching to a document only checks that the
  document is in the actor's workspace and not deleted or archived
  (`files.Config.CanUpdateDocument`), not collection memberships.
- **`attachments.createFromUrl`**, presigned PUT uploads, and audit events
  for attachment changes.
