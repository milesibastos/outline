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
  `outline_collections.json`, which holds all 41 Outline tables.
- `checks/`: record validators for Outline's `CHECK` constraints, which
  collections cannot express.
- `cmd/schemagen/`: generates `outline_collections.json` from a Postgres
  database migrated with Outline's Sequelize migrations.

## Regenerating the collections

Migrate a Postgres database with `yarn sequelize db:migrate`, then:

```sh
go run ./cmd/schemagen -dsn postgres://user@localhost/outline -out migrations/outline_collections.json
```

The file is only written once every query has succeeded. schemagen logs the
`CHECK` constraints it finds; add any new one to `checks/`.

Once the schema starts changing on the Go side, new changes go in new
migrations instead.

## How the schema is mapped

| Postgres | PocketBase |
| --- | --- |
| table | base collection, same name (`users` replaces PocketBase's starter auth collection) |
| view (`backlinks`, `collection_users`, `collection_groups`) | dropped; they only alias other tables for old code |
| `CHECK` constraint | record validator in `checks/` |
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
| `tsvector` | dropped, as search moves to SQLite FTS5 |
| composite primary key (`group_users`) | generated `id` plus a unique index on the old key |

Collection and field ids are derived from names, so regenerating is stable.

### Things that behave differently

- **`collectionId` is renamed `outlineCollectionId`**, because PocketBase
  reserves `collectionId` on every record. It affects 12 collections.
- **Empty means `''`, not `NULL`.** PocketBase stores empty text, dates and
  relations as `''`, so `"deletedAt" IS NULL` becomes `"deletedAt" = ''`.
  Unique indexes skip rows where a nullable column is empty, matching
  Postgres, where NULLs never collide.
- **`NOT NULL` is only enforced on relations.** PocketBase's `required` on a
  text, number or bool means non-empty, non-zero or true.
- **Column defaults are not carried.** A new record starts with `false`, `0`
  or `''` unless the Go code sets the value, so code that creates records
  must set Outline's defaults itself (see the `DEFAULT` clauses in
  `server/migrations`). For example: `true` for `teams.sharing`,
  `collections.sharing`, `teams.documentEmbeds` and `shares.allowIndexing`;
  `1` for `views.count`; `'member'` for `group_users.permission` and
  `teams.defaultUserRole`; `'backlink'` for `relationships.type`;
  `'pending'` for `access_requests.status`.
- **Optional foreign keys without `ON DELETE` do not block deletes.**
  Postgres refuses to delete a row that one still points to. PocketBase
  clears the relation instead, so deleting a user blanks, for example,
  `documents.createdById`, `collections.archivedById` and
  `shares.revokedById`. Check for references before deleting.
- **All API rules are locked** (superusers only). Outline's permission
  policies will be enforced in Go handlers, not through PocketBase's API.
- **GIN indexes are dropped**: the trigram index on titles, the search
  vectors, `teams.previousSubdomains` and `documents.ownerIds`.
