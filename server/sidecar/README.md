# Collaboration sidecar

A small Node process that keeps the parts of Outline's server the Go
PocketBase app (`pocketbase/`) cannot run itself: Y.js collaboration through
Hocuspocus, and ProseMirror conversions. It has no Postgres, no Redis and no
Sequelize. It holds no data either. The Go server decides who may open a
document and stores every change.

```
browser ──ws /collaboration/<room>──▶ Go server ──proxy──▶ sidecar (Hocuspocus)
                                         ▲                    │
                                         └── /internal/collaboration.* (auth, load, store)
Go server ──POST /<conversion>──▶ sidecar
```

## Running it

```sh
yarn build:server
SIDECAR_SECRET=... POCKETBASE_URL=http://127.0.0.1:8090 yarn start:sidecar
```

Run the Go server with the same `SIDECAR_SECRET`, and `SIDECAR_URL` pointing at
the sidecar if it is not on the default address.

| Variable                                                                                                        | Default                 |                                                                       |
| --------------------------------------------------------------------------------------------------------------- | ----------------------- | --------------------------------------------------------------------- |
| `SIDECAR_SECRET`                                                                                                | (required)              | Shared with the Go server. Both directions send it as a bearer token. |
| `SIDECAR_PORT`                                                                                                  | `3002`                  |                                                                       |
| `SIDECAR_HOST`                                                                                                  | `127.0.0.1`             | Keep it private: only the Go server should reach it.                  |
| `POCKETBASE_URL`                                                                                                | `http://127.0.0.1:8090` | The Go server.                                                        |
| `COLLABORATION_MAX_CLIENTS_PER_DOCUMENT`, `RATE_LIMITER_COLLABORATION_REQUESTS`, `RATE_LIMITER_DURATION_WINDOW` | as in Outline           | Connection limits, read through `server/env.ts`.                      |

The sidecar skips the rest of `server/env.ts`'s checks, which require a
database, Redis and URLs it does not use.

## Collaboration

The web app is unchanged. It connects to `/collaboration/<room>` on Outline's
origin with the `collaborationToken` from `auth.info`. The Go server proxies the
WebSocket to the sidecar, and the extensions in `extensions/` do what
`server/collaboration` did, through the Go server's internal routes
(`pocketbase/internal/collab`):

- `AuthenticationExtension` asks `collaboration.authenticate` who the token
  belongs to and what they may do with the document, using Outline's document
  policies in Go. It closes connections when their token expires, and when the
  Go server reports an access change.
- `PersistenceExtension` loads rooms with `collaboration.load`. A document
  without state gets its first state from its content, saved with
  `collaboration.initialize`. Changes are saved with `collaboration.store`,
  which keeps Outline's rules: no write when the content is unchanged, state of
  an old generation refused, editors recorded as collaborators, revision count,
  and the `documents.update` event. State over the maximum length is flattened
  and starts a new generation. The Markdown text is saved with each change so
  the search index stays current.
- `ViewsExtension` reports editing to `collaboration.view` once a minute.
- `APIUpdateExtension` merges changes the Go server saved outside
  collaboration into open rooms when it calls `collaboration.reload`.
- Connection limits, editor version checks, awareness identity checks and
  logging reuse the Node server's extensions unchanged.

Without Redis there is one sidecar process. Editors of a room are tracked in
memory until the room is saved.

## Conversion API

Every route is `POST /<route>` with a JSON body and
`Authorization: Bearer $SIDECAR_SECRET`. It answers `200` with a JSON object, or
an error status with `{error, message}` (`400 validation_error` for bad input).
Content is ProseMirror JSON and state is base64-encoded Y.js.

| Route                      | Body                                                                                                    | Response                  |
| -------------------------- | ------------------------------------------------------------------------------------------------------- | ------------------------- |
| `markdown.toProsemirror`   | `{markdown}`                                                                                            | `{content}`               |
| `prosemirror.toMarkdown`   | `{content, title?, commonMark?}`                                                                        | `{markdown}`              |
| `prosemirror.toPlainText`  | `{content}`                                                                                             | `{text}`                  |
| `prosemirror.toHTML`       | `{content, title?, includeStyles?, includeHead?, includeMermaid?, centered?, baseUrl?, headingPrefix?}` | `{html}`                  |
| `prosemirror.toState`      | `{content}`                                                                                             | `{state}`                 |
| `state.toProsemirror`      | `{state}`                                                                                               | `{content}`               |
| `prosemirror.diff`         | `{before?, after, ...HTML options}`                                                                     | `{html}`                  |
| `documents.applyUpdate`    | `{state?, content?, text?, markdown, editMode?, findText?, actorId?}`                                   | `{content, text, state?}` |
| `collaboration.reload`     | `{documentId}`                                                                                          | `{ok}`                    |
| `collaboration.disconnect` | `{userIds?, collectionId?, documentIds?}`                                                               | `{ok}`                    |

`documents.applyUpdate` is `DocumentHelper.applyMarkdownToDocument`: `editMode`
is `replace` (default), `append`, `prepend` or `patch` (with `findText`). The
returned `state` carries the edit as one Y.js change, so after saving it the Go
server calls `collaboration.reload` and open editors receive it.

`collaboration.disconnect` replaces `AuthenticationExtension.invalidate`. A
connection closes when it matches every property given, and its client
reconnects at once if it kept access. Group membership is not known here, so
for a group change the Go server passes the group's members as `userIds`.
`collectionId` matches the collection the document was in when the connection
was authorized.

`GET /_health` answers `{ok: true}` without the secret.

## Tests

```sh
yarn vitest run --project sidecar
```

These run without a database, which also checks that nothing the sidecar
imports needs one.
