# Fork architecture

This document describes how the fork's server differs from upstream's.
Upstream's architecture is in [docs/ARCHITECTURE.md](../ARCHITECTURE.md) and [docs/SERVICES.md](../SERVICES.md); those files are kept as upstream wrote them, so the two can be compared.
The detailed reference for the Go server is [pocketbase/doc.go](../../pocketbase/doc.go) and the package docs under `pocketbase/internal/`.

## Runtime

Upstream runs a Node server (web, worker, websockets, collaboration and cron services) with Postgres and Redis.
The fork runs two processes and a data directory:

```
browser ─┬─ HTTP /api/*, /auth/*, the SPA ───────────▶ Go server (PocketBase) ──▶ pb_data/
         ├─ SSE  /api/realtime (live updates) ───────▶      │                     data.db, auxiliary.db
         └─ WS   /collaboration/<room> ──────────────▶      │ reverse proxy        storage/ (or S3)
                                                            ▼
                                      Node sidecar (Hocuspocus, ProseMirror, no database)
                                            │
                                            └─ POST /internal/collaboration.* ─▶ Go server
                 Go server ─ POST /<conversion> (markdown, HTML, import, emails) ─▶ sidecar
```

- The Go server is the only process that touches the database.
  It serves the web app, the API, sign-in, files, live updates, jobs and cron.
- The sidecar keeps no data.
  It holds the Y.js documents that are open, and it stores every change through the Go server's internal routes, authenticated with `SIDECAR_SECRET`.
- The browser only talks to the Go server's origin, so the web app needs no new URLs.
- One replica of each process: one process owns the SQLite file, and the sidecar keeps open documents in memory.

## What replaced what

| Upstream piece | Upstream location | Fork replacement | Fork location |
| --- | --- | --- | --- |
| Koa API server, RPC routes `POST /api/<model>.<action>` | `server/routes/api/` | Go handlers bound under `/api` with the same middleware order (envelope, auth, CSRF, rate limits, validation) | `pocketbase/internal/<group>/`, `internal/service`, `internal/api` |
| Sequelize models and migrations | `server/models/`, `server/migrations/` | PocketBase collections generated from the migrated Postgres schema; Go migrations from then on | `pocketbase/migrations/`, `cmd/schemagen`, `records/`, `checks/` |
| Model hooks and `Model.insertEvent` | `server/models/` | Record hooks and audited writes through a request context | `internal/events`, `internal/reqctx`, `internal/repo` |
| Policies (cancan) | `server/policies/` | Go policies that return the granting membership ids, as Outline's do | `internal/policy` |
| Presenters | `server/presenters/` | Go presenters with the same JSON shapes | `internal/present` |
| Bull queues, processors, tasks | `server/queues/` | A job queue and an events outbox in SQLite | `internal/jobs` |
| Scheduled tasks | `server/queues/tasks/` (with a cron schedule) | PocketBase cron jobs | `internal/cleanup`, `internal/jobs` |
| Redis locks, caches, counters, short-lived keys | `server/utils/`, `server/storage/redis` | One writer plus transactions; `_kv` table; in-memory cache with expiry | `internal/kv`, `internal/cache` |
| Postgres full-text search, trigram index | `plugins/search-postgres` | SQLite FTS5 tables kept current by triggers, bm25 ranking, english stop words | `migrations/1764612100_outline_search.go`, `internal/documents` |
| socket.io with the Redis adapter | `server/services/websockets.ts`, `WebsocketsProcessor` | PocketBase realtime (SSE) on the `outline` topic, same event names and payloads | `internal/realtime`, `app/utils/PocketBaseRealtime.ts` |
| Hocuspocus inside the server | `server/collaboration/` | Hocuspocus in the sidecar, with extensions that call the Go server | `server/sidecar/`, `internal/collab` |
| ProseMirror and Markdown helpers | `server/models/helpers/` | The same Node code, called over HTTP | `server/sidecar/content.ts`, `internal/content` |
| Passport sign-in providers, JWT cookies | `plugins/*/server/auth`, `server/middlewares/passport.ts` | PocketBase auth (`accounts` collection, `_externalAuths`) with Outline's workspace rules ported to Go; the session cookie holds a PocketBase token with a `teamId` claim | `internal/auth`, `internal/userauth` |
| File storage (local, S3) | `server/storage/files/` | PocketBase's filesystem, under the same storage keys | `internal/files` |
| Email templates and mailer | `server/emails/` | Go templates queued as `EmailTask` jobs, sent through PocketBase's mailer | `internal/mail` |
| OAuth provider, MCP server | `server/routes/oauth`, `server/mcp` | Go ports | `internal/oauth`, `internal/mcp` |
| Plugins (Slack, GitHub, GitLab, Gitea, Linear, Figma, Notion, Iframely, webhooks) | `plugins/` | Go packages, one per plugin | `internal/slack`, `internal/github`, ... |
| Serving the SPA, share pages, embeds | `server/routes/app.ts` and friends | Go web package with `window.env` and the CSP | `internal/web`, `internal/shares` |
| Docker image, Postgres, Redis | `Dockerfile`, `docker-compose.yml` | One image with the Go server and the sidecar; compose with two services | `pocketbase/Dockerfile`, `pocketbase/docker-compose.yml` |
| Data | Postgres | One-off import from Postgres, verified against the source | `internal/pgimport`, `import-postgres` command |

`pocketbase/internal/porting/map.txt` records this mapping for every Node source file, and its test fails when a file has no rule.
See [WORKING.md](WORKING.md) for how to keep it current.

## Data model differences

The schema keeps Outline's tables, column names and UUID ids, so importing a Postgres database is a copy.
How each Postgres type, key and index maps to PocketBase, and the differences that follow (`outlineCollectionId`, empty strings in place of NULL, column defaults only through `records.New`, locked API rules), are in "How the schema is mapped" and "Things that behave differently" in `pocketbase/doc.go`.
Two choices change the shape of the data itself:

- People are `accounts`, a PocketBase auth collection with one record per email. Outline's `users` stay one record per workspace and point at their account, because an auth collection cannot hold one email twice.
- `events.actorId` and `userId` are text, not relations, so deleting a user does not cascade into the audit log.

## Behavior that differs on purpose

The default is that the Go server answers exactly as the Node server.
These are the recorded exceptions:

- `documents.update` answers 409 when the collaborative state changes during the request; Node would wait on a row lock and answer 200 (#71).
  `documents.restore` retries up to three times for the same reason.
- Redis mutexes have no port (see `internal/cache` in `pocketbase/doc.go`).
- PocketBase's `POST /api/batch` and Outline's `batch` endpoint share a path; `service.Bind` intercepts it ahead of PocketBase's route (#81).
- `teams.previousSubdomains` and `documents.ownerIds` had GIN indexes in Postgres and have no index in SQLite.
- Update telemetry (`server/utils/updates.ts`) is not ported, by decision.
- Rate limit counters and caches live in the process's memory, so they reset when it restarts, where Redis would have kept them.

## Changes to upstream code

Outside `pocketbase/`, the fork keeps its edits to upstream files few, so that upstream merges stay easy.
Against upstream commit `8fc0e94` (the commit in `pocketbase/internal/porting/synced.txt`), they are:

- `server/sidecar/` (new): the collaboration and conversion sidecar.
- `app/utils/PocketBaseRealtime.ts` (new) and `app/components/WebsocketProvider.tsx`: the client picks socket.io when `window.env.REALTIME_TRANSPORT` is `socket.io` (set by the Node server's `server/presenters/env.ts`) and PocketBase realtime otherwise.
- `server/models/helpers/MarkdownEditHelper.ts` (split out of `DocumentHelper.tsx`), `HTMLHelper.ts`, `ProsemirrorHelper.tsx`, `server/emails/snippets.ts`, `server/commands/documentImporter.ts`, `documentCollaborativeUpdater.ts` and `server/utils/embeds.ts`: changes that let the sidecar load this code without the database, and the embed fix (#165).
- `server/env.ts` (`Environment.validateOnStart`, off in the sidecar), `server/errors.ts` (`PayloadTooLargeError`).
- `server/utils/environment.ts` and `.env.sample`: an `SSL_CERT_FILE` that holds PEM is OpenSSL's CA bundle and does not set `SSL_CERT` (#167); this fixes a Node bug the fork found, and diverges from upstream.
- `.github/workflows/pocketbase.yml` and `pocketbase-publish.yml` (new); `docker.yml` and `docker-nightly.yml` only run in `outline/outline`.
- `package.json` (`start:sidecar`), `vitest.config.mts`, `.dockerignore`.

To list them again after a sync, diff against the commit in `synced.txt` with `pocketbase/` excluded.
