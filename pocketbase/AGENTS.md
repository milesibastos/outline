# The Go server

This directory is the fork's server: Outline's API rewritten in Go on PocketBase.
The reference is [doc.go](doc.go) and the package doc of each directory under `internal/`; how the fork differs from upstream is in [docs/fork](../docs/fork/README.md).

## Porting from Node

- Read the Node implementation and its tests before writing Go. The Go server answers the same request with the same response, error id and status, unless [docs/fork/ARCHITECTURE.md](../docs/fork/ARCHITECTURE.md) lists the difference.
- Rewrite the Node tests in Go, in `*_node_test.go` files that keep the Node test titles as subtest names.
- Move the Node file's rule in `internal/porting/map.txt` to `ported` or `partial` in the same pull request, with the Go package as the target. The package doc of `internal/porting` explains the statuses.
- A new package gets one `Register` line in `main.go` and one line in the layout list of `doc.go`; its details go in its own package doc.

## Conventions that are easy to miss

- Create records with `records.New` or `records.NewIn`, which apply Outline's column defaults; `core.NewRecord` does not.
- Save the embedded record (`tx.Save(d.Record)`, not `tx.Save(d)`): a wrapper type compiles but skips the record hooks.
- Sequelize's `save({ hooks: false })` is `documents.WithoutHooks(ctx)`, and `save({ silent: true })` is `records.SaveSilent`.
- Work that needs the actor after a commit goes through `events.AfterCommit`; `OnRecordAfter*Success` hooks may get an app without the request context.
- Every migration file calls `m.Register` itself; a helper that registers two migrations loses the second without a warning.
- `unaccent_lower` exists only in this binary, so it must not appear in stored schema (indexes, views, triggers).
- Tests that publish events use the format the app stores (JSON as raw bytes), not Go maps.
- Audit a new collection as Node does: keep the Node model's `@SkipChangeset` fields out of `events` (`skippedChanges` in `internal/events`).
- With other branches in flight, add a new form of a shared API and keep the old one, instead of renaming or removing it.

## The sidecar

`../server/sidecar/` runs Y.js collaboration and content conversions with no database.
It must not import Node task or model modules, which load the database when imported: isolate the database access in the upstream helper (a lazy import) instead of copying code, and after a build `require` the compiled sidecar to check it loads without `DATABASE_URL`.
Test reused Node code without the variables only the Node server sets, such as `URL`.

## Checks

```bash
gofmt -l . && go build ./... && go vet ./... && go test ./...
yarn test --project server-sidecar      # from the repository root, for sidecar changes
```

Then run the binary: `.claude/skills/verify` drives the HTTP API, and `.claude/skills/verify-web` runs upstream's web app against the Go server and the real sidecar in a browser.
The CI workflow `.github/workflows/pocketbase.yml` runs the same checks and the image under docker compose.
