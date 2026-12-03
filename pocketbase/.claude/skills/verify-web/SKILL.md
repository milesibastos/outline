---
name: verify-web
description: Run Outline's real web app against the Go PocketBase server and the Node collaboration sidecar (no Node server, Postgres or Redis) and drive it in a headless browser through the main user scenarios, with screenshots.
---

# Verify the web app on the Go server

The browser talks only to the Go server: the API under `/api`, live updates
over PocketBase realtime (`/api/realtime`, server-sent events), and
collaborative editing over the `/collaboration` websocket, which the Go
server proxies to the Node sidecar. The client picks PocketBase realtime
because the Go server's `window.env` has no `REALTIME_TRANSPORT`; the Node
server sets it to `socket.io`.

## Build

From the repository root (about 4 minutes cold):

```bash
# Yarn 4 without corepack, which cannot reach repo.yarnpkg.com in cloud sessions
mkdir -p ~/.yarn4 && (cd ~/.yarn4 && npm pack @yarnpkg/cli-dist@4.18.0 && tar xzf yarnpkg-cli-dist-4.18.0.tgz)
YARN_HTTPS_CA_FILE_PATH=/root/.ccr/ca-bundle.crt node ~/.yarn4/package/bin/yarn.js install --immutable
node ~/.yarn4/package/bin/yarn.js vite:build   # the client, in build/app
node ./build.js                                 # the sidecar, in build/server/sidecar
(cd pocketbase && go build -o ~/.vbin/opb .)   # outside /tmp, see the verify skill
```

## Run the scenarios

```bash
export DATA=$(mktemp -d)/verify-web     # start from an empty workspace
pocketbase/.claude/skills/verify-web/start.sh
NODE_PATH=$(npm root -g) node pocketbase/.claude/skills/verify-web/scenarios.js
NODE_PATH=$(npm root -g) node pocketbase/.claude/skills/verify-web/analytics.js
```

`start.sh` serves the Go server on http://localhost:18090 with a fake OIDC
provider (the verify skill's `fakeoidc.py`, on 18096) and the sidecar on
18092. Use `localhost`, not `127.0.0.1`, in the browser: the OIDC state
cookie is set on the host the sign-in starts from. The scripts sign in as
Ana (who creates the workspace) and Bruno by rewriting `$DATA/who.json`
(`lib.js` holds the shared harness).
Each step prints OK or FAIL with the failed requests and console errors of
the step; screenshots go to `$DATA/screenshots`.

`scenarios.js` covers: sign-in, creating a collection and a document,
both appearing live in another tab, two tabs and then two users editing the
same document, the text surviving a reload, star, search, a comment appearing
live, an image upload that loads after a reload, history, publishing to the
web and opening the link signed out, inviting a user, adding them to a private
collection (it appears live for them), renaming the workspace (live for the
other user), deleting and restoring a document (live), and the settings pages.
`analytics.js` saves Google Analytics, Matomo and Umami settings and checks
the scripts load under the Content Security Policy.

Expected noise: a signed-out share page gets a 401 from `auth.info`, and a
tab still showing a deleted document gets a 404 from `relationships.list`,
as with the Node server.

## Develop the client against the Go server

Run Vite next to the Go server, with `PORT` set to the port of `URL` in both,
so that the Go server's page loads the client from Vite on `PORT+1`:

```bash
PORT=18090 URL=http://localhost:18090 node ~/.yarn4/package/bin/yarn.js vite:dev &
NODE_ENV=development PORT=18090 pocketbase/.claude/skills/verify-web/start.sh
```

## Driving tips

- New collections: the command bar (Ctrl+K, "New collection") opens the
  dialog reliably in headless Chromium; the sidebar button does not. Pause
  between the bar's keystrokes: it filters asynchronously.
- The first character typed into a new document's title saves it, and the
  new URL remounts the editor: wait for the URL before typing the rest, or
  the rest lands in the body. Type into the editor with a small delay.
- Comments post with the Post button, not Enter. Settings forms read typed
  input, not `fill()`, and the workspace name saves on blur.
- A document nested in a collection shows in the sidebar only while the
  collection is expanded, so watch for live changes from the collection page.
