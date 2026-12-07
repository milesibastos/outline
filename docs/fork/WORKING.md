# Working on the fork

How to change this repository and keep it a fork that can still take upstream's changes.
Read [STRATEGY.md](../../STRATEGY.md) first for which changes belong here at all.

## Where a change goes

| The change is about | Write it in | Notes |
| --- | --- | --- |
| Server behavior: API, sign-in, policies, jobs, emails, plugins | `pocketbase/` (Go) | Port it from the Node code; see [pocketbase/AGENTS.md](../../pocketbase/AGENTS.md). |
| Collaborative editing or content conversion (Markdown, HTML, imports, email snippets) | `server/sidecar/`, reusing upstream helpers in place | The sidecar has no database. |
| The web app or the editor | `app/`, `shared/` | Upstream's code. Change it only to remove a server dependency, behind a switch the Node server still works with. |
| Upstream's Node server | `server/`, `plugins/` | Leave it alone, except to merge upstream, to let the sidecar load it, or to fix a bug the fork also runs (record it as a divergence). Never delete it. |
| Fork documentation | `docs/fork/`, `STRATEGY.md`, `pocketbase/doc.go`, package docs | Upstream's documents stay as they are. |

## Porting, conventions and checks

The rules for writing Go in `pocketbase/` (porting from Node, test parity, the porting map, the conventions that are easy to miss, the sidecar's limits and the checks to run) are in [pocketbase/AGENTS.md](../../pocketbase/AGENTS.md), where agents working on the Go server read them.

## Syncing with upstream

`pocketbase/internal/porting/synced.txt` holds the upstream commit the Node code matches.
`go run ./cmd/upstream` lists the Node files upstream changed since then, grouped by their rule in `map.txt`; its package doc (`pocketbase/cmd/upstream/main.go`) has the commands, and the package doc of `internal/porting` has the sync steps.
Examples: #82 and #158.

## Upgrading PocketBase

PocketBase left GitHub after v0.40.6.
The module is `ganigeorgiev.com/pocketbase/pocketbase`, and releases are at https://ganigeorgiev.com/pocketbase/pocketbase.
The steps, and what the server relies on that a release may change, are in "Upgrading PocketBase" in `pocketbase/doc.go` (#170).

## Pull requests

- Code, comments, documentation and pull request descriptions are in English.
- Simplify the diff and pass the local checks before opening a pull request.
- Stack a pull request only when it depends on the code below it, and keep stacks short; merge a stack only when every pull request in it is approved.
- Squash merge.
- Before pushing a fix to a branch, check that its pull request is still open; if it was merged, the fix goes in a new pull request from `main`.
