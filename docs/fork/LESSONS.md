# Lessons and findings

What the port taught, grouped by area.
Add new entries to the area they belong to, with the pull request that holds the fix.

## PocketBase

- Auth collections need a unique email.
  Outline lets one person belong to several workspaces, so people are `accounts` (an auth collection) and Outline's `users` stay one record per workspace (#3).
- `core.NewRecord` ignores Outline's column defaults.
  Records made with it start with null JSON fields; the web app broke on a null `notificationSettings`.
  Create records with `records.New` or `records.NewIn` (#118).
- Autodate fields take two clock readings.
  `createdAt` and `updatedAt` of a new record could land a millisecond apart, which made a new document read as "updated".
  `records.Register` now gives both one timestamp (#168), and publishing a new document saves silently, as Node's `documentCreator` does (#169).
- `record.Set` ignores autodate fields.
  The Postgres import lost `createdAt` and `updatedAt` until it used `SetRaw` (#13).
- `SaveNoValidate` still runs hooks.
  Collaboration saves counted two revisions where Node counts one; `documents.WithoutHooks` is the Go form of `hooks: false` (#166).
- Relations cascade, and cascades run hooks without the request context.
  Deleting a user deleted their entries in the audit log; `events.actorId` and `userId` are plain text instead.
  Since v0.43.0 cascades inherit the deleting request's context, so `records.Register` runs them with the app's own context (#170).
- PocketBase owns some routes Outline also wants.
  `POST /api/batch` collided with Outline's `batch` (#81), and two packages registering `GET /sse` made the router panic at startup.
  The job queue also panics on a duplicate processor name.
- A migration takes the name of the file that calls `m.Register`.
  A shared helper that registers two migrations silently drops the second.
- A binary under the temp directory runs in `go run` mode, with SQL logging and automigrate on.
  Build test binaries outside `/tmp`.
- The Authorization header is PocketBase's.
  Since v0.42.0 PocketBase refuses tokens it cannot resolve, which broke API keys and OAuth tokens until `api.AllowOutlineTokens` (#170).
- PocketBase moved off GitHub after v0.40.6.
  Releases are at https://ganigeorgiev.com/pocketbase/pocketbase and the Go module proxy serves them (#170).

## SQLite

- No row locks.
  Go cannot wait for the editor the way Node does, so `documents.update` answers 409 when the collaborative state changes mid-request, and `documents.restore` retries (#71).
- One long transaction blocks every writer.
  Emptying the trash in one transaction stopped the whole server; it now deletes 100 documents per transaction, like Node's `findAllInBatches` (#28).
- `lower()` folds ASCII only, and there is no `unaccent`.
  Name searches missed accented names until the binary registered `unaccent_lower` (#139).
- FTS5 is not `to_tsquery`.
  Postgres drops English stop words; FTS5 matched them until the query builder removed them (#149).
- Saving a whole record overwrites every column.
  An import task saving its import record undid a cancel made meanwhile; tasks reload inside the transaction and change only their own fields (#111).

## Parity with Node

- Ported Node tests find what Go tests written from scratch miss.
  They found template differences on the first day (#39), and out-of-range filter dates, the order of that error against authorization, and bare embed URLs at the very end (#138, #150, #152).
- Node checks a request in a set order.
  It paginates before it validates on most routes and charges rate limits before authentication; the same bad request got a different error in Go until #159.
- The browser finds what unit tests do not.
  Read-only routes refused the session cookie for CSRF (#50), new users landed on the wrong page (#164), and new workspaces lacked the Welcome collection (#120).
- Some Node behavior looks like a bug and stays.
  The duplicate mention email, the rate limiter counting static assets and HeadlessChrome treated as a bot are the same on both servers, so parity keeps them.
- Audited writes must skip the same fields as Node.
  Passkey keys reached the audit log until `user_passkeys` joined `skippedChanges` (#132).

## The sidecar

- Node task and model modules load the database when imported.
  The sidecar's tests passed while the built sidecar crashed with "DATABASE_URL is not set".
  The sidecar imports helpers, not tasks or models; check by requiring the compiled module (#127, #130).
- Prefer a lazy import in the upstream helper to a copy.
  `server/emails/snippets.ts` imported the database at the top; making that import lazy let the sidecar reuse the file (#126).
- Test reused Node code without Node-only variables.
  `HTMLHelper.inlineCSS` needed `URL`, which vitest sets and the sidecar does not have (#126).

## Environment and deploy

- Only a realistic environment finds startup bugs.
  `*_FILE` secrets read `SSL_CERT_FILE`, OpenSSL's CA bundle variable, as Outline's certificate, and the server refused to start; Node had the same bug (#167).
- Use `localhost` in browser checks.
  Starting on `127.0.0.1` and returning on `localhost` loses the OIDC state cookie.
- Behind a reverse proxy, set the trusted proxy header, or every user shares the proxy's rate limits and the sidecar's collaboration throttle.

## Process

- The Node code is the specification, so never delete it.
  Every port read it first, and every upstream sync needs it.
- A file-by-file porting map measures progress and makes upstream syncs possible.
  `TestMap` fails on unmapped files, so new upstream files cannot slip by (#35, #135).
- Squash merges hide upstream ancestry.
  `git merge-base` cannot find the sync point, so `synced.txt` records it (#35, #82).
- Parallel work collides on shared files.
  `main.go`, `doc.go` and `map.txt` got one line per package, and small map-only pull requests (#78, #80, #84, #85).
- Do not rename or remove a shared API while other branches use it.
  Add the new form and keep the old one (#111).
- Check that a pull request is open before pushing a fix to its branch.
  A fix pushed after a squash merge never reached `main` until #151.
- Run the binary before opening a pull request.
  A processor passed its tests and never ran in the real binary, because its filter saw JSON as raw bytes.
- An automated reviewer that reads the Node code catches security bugs.
  See the table in [HISTORY.md](HISTORY.md).
