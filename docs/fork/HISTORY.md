# History of the port

How the fork went from upstream Outline to a Go server on PocketBase.
Times are UTC.
The work was done by the repository owner with Claude Code: a coordinating session, about 60 parallel task sessions, and a separate automated review session that reviewed every pull request, pushed fix commits and posted a merge recommendation.

## Starting point

A read-only survey of the upstream backend on 2026-12-01 measured what depended on Postgres and Redis:

- 45 Sequelize models, about 60 migrations, 99 model hooks, 187 transaction calls, row locks in about 10 places and raw SQL in about 50 files.
- An RPC API of 218 endpoints, 32 policy files and 42 presenters.
- Bull queues with 33 processors and over 70 tasks, cron, rate limits, mutexes and caches on Redis.
- Hocuspocus for the editor's Y.js state and socket.io with a Redis adapter for live updates.
- 57 files that convert ProseMirror documents to Markdown, HTML and search text, with no mature Go equivalent.
- Search on Postgres `tsvector` with a trigger and a GIN index.

The web app talks to the server only through `app/utils/ApiClient.ts`, so the whole server could be replaced without rewriting the client.

## Decisions

| Date | Decision | Alternative | Why, and what followed |
| --- | --- | --- | --- |
| 2026-12-01 | Rewrite the server in Go on PocketBase | Keep the Node server and use PocketBase only for data, files and sign-in (the survey's first recommendation) | One binary, one SQLite database, no Redis. The cost was porting about 218 endpoints, the policies and the queues. |
| 2026-12-01 | Keep Y.js collaboration and ProseMirror conversions in a Node sidecar with no Postgres or Redis | Rewrite the conversions in Go | Go has no mature ProseMirror or Y.js; the sidecar (#15) runs the editor end to end and the web app does not change. |
| 2026-12-01 | Identity in an `accounts` auth collection; Outline's `users` stay one per workspace | Make `users` the auth collection | PocketBase needs a unique email per auth collection, and Outline lets one person join several workspaces (#3). |
| 2026-12-01 | No row locks: every write runs in a transaction on one connection | Emulate `SELECT ... FOR UPDATE` | SQLite has one writer at a time; the spike measured about 2,300 audited transactions per second (#4). |
| 2026-12-02 | Never delete the Node code; the cutover only takes Node, Postgres and Redis out of the deploy | Delete Node code as Go covers it | The Node code stays the specification and the base for upstream merges. |
| 2026-12-02 | Rewrite the Node tests of each area in Go | Write Go tests from scratch | The first ported tests found real differences on day one (#39), and kept finding them until the end. |
| 2026-12-02 | Track upstream changes and reapply them in Go | Freeze the fork | `porting/map.txt` and `cmd/upstream` (#35); first sync in #82. |
| 2026-12-02 | Live updates move from socket.io to PocketBase realtime | Keep socket.io with Redis | One less Redis dependency; the client gained `PocketBaseRealtime.ts` behind a switch (#42). |
| 2026-12-03 | Do not port update telemetry | Port `server/utils/updates.ts` | The owner's call during the final audit. |
| 2026-12-04 | Upgrade PocketBase to v0.43.0 from its new host | Stay on v0.40.6, the last GitHub release | PocketBase moved off GitHub; #170 moved to `ganigeorgiev.com/pocketbase/pocketbase`. |

## Plan

The roadmap split the work into phases with task codes (F3.1, F5.2, ...), each with a status, dependencies, pull requests and a size:

| Phase | Scope | Main pull requests |
| --- | --- | --- |
| F0 | Foundation: schema as collections, FTS5 search, data access, files, Postgres import | #1, #2, #4, #6, #7, #13 |
| F1 | Sign-in: OIDC, Google, Slack, Microsoft, Discord, email links and codes, API keys, passkeys | #3, #9, #11, #17, #19, #27 |
| F2 | Collections and documents: endpoints, memberships, search, trash, templates, import and export | #18, #20 to #24, #28, #29, #31 to #33, #51, #62, #69, #71, #83, #107, #111, #127, #128, #130 |
| F3 | The rest of the API: users, groups, teams, stars, pins, comments, shares, revisions, notifications, OAuth, webhooks, batch, views, events | #34, #36, #37, #41, #43, #44, #46 to #49, #52, #54, #56, #60, #63, #67, #70, #72 to #74, #76, #81, #88, #92, #95 |
| F4 | Background work: job queue, cron, processors and tasks | #14, #53, #57, #58, #65, #66, #68, #86, #110, #113, #117, #119, #121 to #123, #129, #133 |
| F5 | Live updates on PocketBase realtime | #42 |
| F6 | Email templates and notification emails | #40, #87, #94, #126, #132 |
| F7 | Integrations: Slack, GitHub, GitLab, Gitea, Linear, Figma, Notion, Iframely, MCP | #64, #90, #91, #93, #96, #98, #100 to #106 |
| F8 | Serving the web app, share pages and embeds from Go | #38, #99, #124, #125 |
| F9 | Cutover: test parity, deploy image, Go-only deploy, data migration, upstream tracking | #35, #82, #135 to #153 |
| F10 | Replace the sidecar with Go | Not planned; the strategy keeps the sidecar |

Tasks were run in waves of parallel sessions: every task with no pending dependency started at once, and the next wave started as soon as something merged.
Each session got a written brief: the Node files to port, the Node tests to mirror, the Go package to write and the rules for shared files (`main.go`, `doc.go`, `map.txt`).

## Timeline

| When (UTC) | What happened |
| --- | --- |
| 2026-12-01 18:24 | Project starts with the backend survey. |
| 2026-12-01 18:39 | Four spikes in parallel (schema, sign-in, data access, files); the owner chooses the Go rewrite. |
| 2026-12-01 19:40 | First stack on `main`: schema, search, sign-in, data access, files (#1 to #6). |
| 2026-12-01 19:55 | Gap map: Go covers about 10 of 250 endpoints. The sidecar decision follows. |
| 2026-12-01 20:45 | `import-postgres` (#13): 30,000 documents imported and verified in 19 seconds. |
| 2026-12-02 11:20 | First planned merge: 13 pull requests (documents and collections API, sidecar, job queue, sign-in). |
| 2026-12-02 14:39 | Roadmap with 11 phases published; Go answers 57 of 218 endpoints. |
| 2026-12-02 15:26 | Definition of done: every roadmap task, then a local build exercised in a browser. |
| 2026-12-02 15:27 | Wave 1: nine sessions. Wave 2 follows at 15:51 with seven more. |
| 2026-12-02 17:07 | The Go server serves the web app (#38); with #47 and #50, sign-in reaches Home on Go alone. |
| 2026-12-02 19:16 | Live updates on PocketBase realtime (#42). |
| 2026-12-02 19:50 | Wave 3: MCP, Slack with unfurls, shares. |
| 2026-12-02 23:30 | Slack and unfurl plugins stack merged (#91 to #106). |
| 2026-12-03 03:52 | Upstream's web app runs against the Go server in 19 browser scenarios (#118). |
| 2026-12-03 05:44 | Phases F0 to F8 done; F9 starts with six sessions. |
| 2026-12-03 07:10 to 12:24 | Usage limits stop every session for about five hours. |
| 2026-12-03 12:26 | Deploy image with the Go server and the sidecar (#136). |
| 2026-12-03 16:44 | Go-only deploy and the cutover runbook (#153). |
| 2026-12-03 17:06 | Phase F9 done; test parity pull requests merged. |
| 2026-12-03 17:45 | Final audit: the review leftovers become eleven follow-up tasks, merged in #151, #154 and #156 to #169. |
| 2026-12-03 18:14 | First end-to-end acceptance run finds one difference (the landing page after sign-in, #164). |
| 2026-12-03 23:00 | Second run finds a startup bug with `SSL_CERT_FILE` set (#167). |
| 2026-12-04 01:02 | Last audit fix merged (#169); 154 pull requests merged, none open. |
| 2026-12-04 01:20 | Final acceptance on `8874ede`: 98 of 98. |
| 2026-12-04 19:37 | PocketBase upgraded to v0.43.0 from its new host (#170). |

## What the automated review found

Almost every pull request got a fix commit from the review session.
Some of the serious ones, all fixed before merge:

| PR | Finding |
| --- | --- |
| #28 | Emptying the trash ran in one SQLite transaction and blocked every write. |
| #37 | An invited user's `jwtSecret` was written in plain text to the event and the job payload. |
| #40 | The author's name went unescaped into the From header and could spoof the sender. |
| #48 | `relationships.list` returned other users' drafts with their content. |
| #49, #74 | The SSRF-safe fetch client missed internal addresses, and fullwidth or IDNA hostnames passed the check. |
| #54 | The webhook signing secret's ciphertext went into the audit log. |
| #56 | Without `SECRET_KEY`, email link tokens could be forged. |
| #72 | OAuth client secrets imported from Postgres never matched, because Go skipped Node's JSON layer. |
| #93 | `IFRAMELY_API_KEY` leaked into logs and errors. |
| #132 | Passkey public keys and counters went into the audit log; Node marks them `@SkipChangeset`. |
