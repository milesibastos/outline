# The PocketBase fork of Outline

This repository, `milesibastos/outline`, is a fork of [outline/outline](https://github.com/outline/outline).
The web app, the editor and the API are upstream's.
The server is rewritten in Go on [PocketBase](https://pocketbase.io), in `pocketbase/`, and runs with one SQLite file and no Postgres or Redis.
Y.js collaboration and ProseMirror conversions stay in Node, in a small sidecar with no database (`server/sidecar/`).

The upstream Node server is still in the repository, unchanged apart from a few listed edits, but the fork no longer deploys it.
It is the specification the Go server is ported from, and the base for merging upstream changes.

## Read these first

| Document | What it answers |
| --- | --- |
| [STRATEGY.md](../../STRATEGY.md) | Why the fork exists, the principles it holds to, and which changes it accepts or resists. |
| [ARCHITECTURE.md](ARCHITECTURE.md) | How the fork's server differs from upstream's, piece by piece. Compare it with [docs/ARCHITECTURE.md](../ARCHITECTURE.md) and [docs/SERVICES.md](../SERVICES.md), which describe upstream and are kept as they are. |
| [WORKING.md](WORKING.md) | How to change the fork: where a change goes, upstream syncs, PocketBase upgrades and pull requests. The rules for Go code are in [pocketbase/AGENTS.md](../../pocketbase/AGENTS.md). |
| [STATUS.md](STATUS.md) | What is done, what is verified, what is left and the known gaps. |
| [HISTORY.md](HISTORY.md) | How the port happened: decisions, phases and a timeline. |
| [LESSONS.md](LESSONS.md) | Findings from the port, grouped by area, that are easy to get wrong again. |

The Go server's own reference is the package doc in [pocketbase/doc.go](../../pocketbase/doc.go), with one package doc per directory under `pocketbase/internal/`.
It covers the layout, the schema mapping, search, sign-in, email, deploying, upgrading PocketBase, the cutover from a Node deploy and the sidecar protocol.
The documents here link to it for those details.

## Upstream and the fork side by side

| | Upstream Outline | This fork |
| --- | --- | --- |
| Server | Node.js, Koa, Sequelize | Go on PocketBase (`pocketbase/`) |
| Database | Postgres | SQLite (PocketBase `pb_data/data.db`) |
| Queues, cron, locks, caches | Redis and Bull | SQLite tables (`_jobs`, `_kv`), PocketBase cron, in-memory cache |
| Live updates | socket.io with a Redis adapter | PocketBase realtime (server-sent events) |
| Collaboration | Hocuspocus inside the Node server | Hocuspocus in the Node sidecar, proxied by the Go server at `/collaboration` |
| Content conversions | Node helpers | The same Node helpers, called over HTTP in the sidecar |
| Search | Postgres `tsvector` and GIN | SQLite FTS5 |
| Sign-in | Passport | PocketBase auth with Outline's workspace rules in Go |
| Files | Local disk or S3 | PocketBase storage, local disk or S3 |
| Deploy | Node image, Postgres, Redis | `pocketbase/Dockerfile` and `pocketbase/docker-compose.yml`: the Go server and the sidecar |
| Web app | React, MobX | The same, with one switch for the live updates transport |

## Quick start

```bash
cd pocketbase
go test ./...                              # the Go server's tests
cp .env.sample .env && docker compose up -d --build   # the deploy, see "Deploying" in doc.go
```

Moving an existing Node deploy with its data is the runbook "Moving from the Node server" in `pocketbase/doc.go`.
