#!/bin/bash
# Starts the stack the web app runs on without Node's server, Postgres or
# Redis: a fake OIDC provider, the Go server serving the built client, and the
# Node collaboration sidecar. Run from anywhere in the checkout; it stops a
# previous run first. Variables:
#   DATA      directory for the PocketBase data and logs (default $TMPDIR/verify-web-data,
#             outside the checkout, as it holds the secret key)
#   BIN       the Go server binary (default ~/.vbin/opb)
#   NODE_ENV  production (built client) or development (Vite dev server on PORT+1)
#   PORT      the port of URL, so that Vite's port is PORT+1 in development
set -e
ROOT=$(git -C "$(dirname "$0")" rev-parse --show-toplevel)
SKILLS=$ROOT/pocketbase/.claude/skills
DATA=$(realpath -m "${DATA:-${TMPDIR:-/tmp}/verify-web-data}")
BIN=${BIN:-$HOME/.vbin/opb}
GO_PORT=18090 OIDC_PORT=18096 SIDECAR_PORT=18092
SIDECAR=$ROOT/build/server/sidecar/index.js
mkdir -p "$DATA"

# The scripts write the user each sign-in gets.
[ -f "$DATA/who.json" ] || echo '{}' > "$DATA/who.json"
[ -f "$DATA/secret" ] || openssl rand -hex 32 > "$DATA/secret"

# Stop what a previous run left on these ports.
pkill -f "fakeoidc.py $OIDC_PORT" || true
pkill -f "serve --http 127.0.0.1:$GO_PORT" || true
pkill -f "$SIDECAR" || true
sleep 0.5

"$BIN" superuser upsert admin@local.test 'Passw0rd!123' --dir "$DATA/pb_data" >/dev/null
python3 -I "$SKILLS/verify/fakeoidc.py" $OIDC_PORT "$DATA/who.json" > "$DATA/oidc.log" 2>&1 &

cd "$ROOT"

# Use localhost everywhere: the OIDC state cookie is lost when sign-in starts
# on 127.0.0.1 and the callback lands on localhost.
NODE_ENV=${NODE_ENV:-production} PORT=${PORT:-$GO_PORT} WEB_ROOT=$ROOT \
URL=http://localhost:$GO_PORT SECRET_KEY=$(cat "$DATA/secret") \
SIDECAR_URL=http://127.0.0.1:$SIDECAR_PORT SIDECAR_SECRET=verify-web \
OIDC_CLIENT_ID=cid OIDC_CLIENT_SECRET=cs OIDC_DISPLAY_NAME=FakeSSO OIDC_DISABLE_REDIRECT=true \
OIDC_AUTH_URI=http://127.0.0.1:$OIDC_PORT/authorize OIDC_TOKEN_URI=http://127.0.0.1:$OIDC_PORT/token \
OIDC_USERINFO_URI=http://127.0.0.1:$OIDC_PORT/userinfo \
  "$BIN" serve --http 127.0.0.1:$GO_PORT --dir "$DATA/pb_data" > "$DATA/go.log" 2>&1 &

SIDECAR_SECRET=verify-web SIDECAR_PORT=$SIDECAR_PORT POCKETBASE_URL=http://127.0.0.1:$GO_PORT \
  node "$SIDECAR" > "$DATA/sidecar.log" 2>&1 &

timeout 30 bash -c "until curl -sf http://127.0.0.1:$GO_PORT/api/health >/dev/null; do sleep 0.2; done"
timeout 30 bash -c "until (echo > /dev/tcp/127.0.0.1/$SIDECAR_PORT) 2>/dev/null; do sleep 0.2; done"
echo "Go server on http://localhost:$GO_PORT, sidecar on $SIDECAR_PORT, fake OIDC on $OIDC_PORT, data in $DATA"
