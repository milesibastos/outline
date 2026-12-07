# Status

Last updated 2026-12-07, on `main` at `5efe533` (#170).

## Summary

The port is complete in code.
Every roadmap phase from F0 to F9 is merged, along with the follow-ups from the final audit.
The Go server answers Outline's API, signs people in, serves the web app and runs jobs, email, imports, exports and integrations without Postgres or Redis.
The final end-to-end acceptance passed 98 of 98 scenarios.
What is left is operational and belongs to the owner: the production cutover and the first release tag.

## Numbers

These are as of the commit above.
The porting map counts come from the first word of each rule in `pocketbase/internal/porting/map.txt`, and the code counts from `find pocketbase -name '*.go'`.

| Measure | Value |
| --- | --- |
| Pull requests merged | 155 (#1 to #170), none open |
| Go code in `pocketbase/` | about 153,000 lines, 69 internal packages |
| Go tests | 287 test files, about 68,000 lines; 20 of them are Node test suites rewritten in Go (`*_node_test.go`), and many more mirror Node tests inside other files |
| Porting map rules | 250 ported, 58 partial, 14 kept in JavaScript, 24 dropped, 1 fork, 1 catch-all `todo` for new upstream files |
| Upstream sync point | `8fc0e94` (`pocketbase/internal/porting/synced.txt`) |
| PocketBase | v0.43.0, module `ganigeorgiev.com/pocketbase/pocketbase` |
| Go | 1.27 |

## Verified

The last acceptance run was on `8874ede` (2026-12-04), the commit before the PocketBase upgrade in #170.
#170 was checked on a local build with the same browser, extended and analytics suites (36/36); the Docker and cutover suites were not rerun after it.

| Suite | Result |
| --- | --- |
| Web app scenarios in a browser (sign-in landing, collections, documents, live updates, collaboration through the Go proxy, stars, search, comments, images, history, publishing, invites, memberships, settings, trash) on the Docker image | 20/20 |
| Extended scenarios: email magic link, API key, signed webhooks, mention email, Markdown zip import, JSON export and re-import, public share, OAuth dynamic client registration with PKCE, MCP | 10/10 |
| Analytics integrations and the Content Security Policy | 6/6 |
| The same 36 on a local build | 36/36 |
| The upstream Node server creating the source data | 20/20 |
| Cutover: the compose `import` service copies the Node deploy's Postgres and files, then the Go deploy is checked in the browser | 6/6 |

No run used a Node server, Postgres or Redis on the Go side.

Not covered end to end, because they need the real external services: the Notion import, the Slack, GitHub, GitLab, Gitea, Linear and Figma integrations, and the image publish workflow.
Unit tests cover them.

## Left to do

1. The owner's sign-off on the acceptance results.
2. The production cutover, with the runbook "Moving from the Node server" in `pocketbase/doc.go`.
3. The first `v*` tag, which publishes the image to `ghcr.io/milesibastos/outline` (the package starts private).
4. Deleting the merged branches.

## Known behavior and gaps

Same as the Node server, kept on purpose:

- A document created already published with a mention sends two mention emails (an upstream bug).
- The default rate limiter counts static assets.
- HeadlessChrome counts as a bot on the magic link page.

Open notes:

- After `records.SaveSilent`, a later normal save of the same in-memory record keeps the old `updatedAt`; no caller does that today.
- One writer at a time: how SQLite holds up under a real team's load, and how often `documents.update` answers 409, is not measured yet.

The differences from Node that are on purpose, such as the 409 and the telemetry that is not ported, are listed in [ARCHITECTURE.md](ARCHITECTURE.md#behavior-that-differs-on-purpose).
F10, replacing the sidecar with Go, is not planned: [STRATEGY.md](../../STRATEGY.md) keeps the sidecar on upstream's editor code.
