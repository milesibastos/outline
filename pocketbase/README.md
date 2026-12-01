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
- `cmd/schemagen/`: generates `outline_collections.json` from a Postgres
  database migrated with Outline's Sequelize migrations.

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
