---
name: verify
description: Build and run the Go PocketBase app in pocketbase/, sign in through a fake OIDC provider and drive its HTTP API (auth, attachments/files, record API, FTS5 search) to verify a change at runtime.
---

# Verify the PocketBase app

The surface is HTTP: Outline's routes (`/auth/*`, `/api/auth.*`,
`/api/attachments.*`, `/api/files.*`) plus PocketBase's superuser record API
(`/api/collections/<name>/records`) for collections that have no Outline
endpoint yet. There is no web UI to drive: sign-in ends on a 404 at `/home`.

## Build and launch

Build to a path **outside** `/tmp`. PocketBase treats a binary under the temp
dir as `go run`, which turns on dev mode (every SQL statement is logged) and
automigrate (dashboard changes get written as migration files).

```bash
cd pocketbase && go build -o ~/.vbin/opb .      # ~45s cold
D=$(mktemp -d)
echo '{"sub":"u1","email":"ana@acme.test","email_verified":true,"name":"Ana"}' > $D/who.json
# The CLI migrates the data dir itself, so create the superuser before serving.
~/.vbin/opb superuser upsert admin@local.test 'Passw0rd!123' --dir $D/pb_data
python3 -I .claude/skills/verify/fakeoidc.py 18091 $D/who.json &   # fake OIDC
URL=http://127.0.0.1:18090 SECRET_KEY=$(openssl rand -hex 32) \
OIDC_CLIENT_ID=cid OIDC_CLIENT_SECRET=cs OIDC_DISPLAY_NAME=FakeSSO \
OIDC_AUTH_URI=http://127.0.0.1:18091/authorize \
OIDC_TOKEN_URI=http://127.0.0.1:18091/token \
OIDC_USERINFO_URI=http://127.0.0.1:18091/userinfo \
  ~/.vbin/opb serve --http 127.0.0.1:18090 --dir $D/pb_data &
timeout 30 sh -c "until curl -sf http://127.0.0.1:18090/api/health >/dev/null; do sleep 0.1; done"
```

`fakeoidc.py` approves every authorize request and serves `who.json` as the
userinfo, so rewrite that file to sign in as someone else. Without a
workspace, the first OIDC sign-in creates one and makes that user admin. It
is a loose stdlib copy of `fakeIdP` in `internal/auth/auth_test.go` that does
not check PKCE or return an id_token, so provider changes in those areas
need the Go tests, not this script.

## Drive it

- Sign in: `curl -s -L -c u.jar -b u.jar $B/auth/oidc`, then
  `curl -b u.jar -X POST $B/api/auth.info`.
- Mutating `/api` calls with the cookie need the CSRF header:
  `-H "x-csrf-token: $(awk '$6=="csrfToken"{print $7}' u.jar)"`.
- Upload like the web client: `attachments.create` returns `form`; post every
  field with `--form-string k=v` plus `-F file=@x` to `/api/files.create`
  (signature alone, no cookie, works). Download: `attachments.redirect?id=`
  302s to a signed `files.get` URL; Range requests work.
- Superuser token: `POST /api/collections/_superusers/auth-with-password`.
  Records created this way skip `records.New`, so Outline's column defaults
  are not applied.
- Search has no endpoint yet: query the FTS5 tables read-only with Python
  (`sqlite3.connect("file:<dir>/data.db?mode=ro", uri=True)`) using the query
  in `doc.go`. There is no sqlite3 CLI in the cloud container.

## Gotchas

- An upload larger than the declared size deletes the attachment record (as in
  Node), so create a fresh attachment before the next probe.
- Background jobs and cron runs are rows in `_jobs` (deleted when they
  succeed; failed ones keep `lastError` for a week), and short-lived keys
  (verification codes, logout tokens) rows in `_kv`. Read them like the FTS5
  tables, or in the dashboard as a superuser.
