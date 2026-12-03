/* oxlint-disable no-console */
/**
 * The collaboration sidecar: a small Node process that keeps the parts of
 * Outline's server the Go PocketBase app (pocketbase/) cannot run itself, Y.js
 * collaboration through Hocuspocus and ProseMirror conversions. It has no
 * Postgres, no Redis and no Sequelize, and holds no data: the Go server
 * decides who may open a document and stores every change.
 *
 *   browser --ws /collaboration/<room>--> Go server --proxy--> sidecar
 *   sidecar --POST /internal/collaboration.* (auth, load, store)--> Go server
 *   Go server --POST /<conversion>--> sidecar
 *
 * Running it:
 *
 *   yarn build:server
 *   SIDECAR_SECRET=... POCKETBASE_URL=http://127.0.0.1:8090 yarn start:sidecar
 *
 * Run the Go server with the same SIDECAR_SECRET, and SIDECAR_URL pointing at
 * the sidecar if it is not on the default address. The settings are:
 *
 * - SIDECAR_SECRET (required): shared with the Go server, both directions
 *   send it as a bearer token.
 * - SIDECAR_PORT (3002) and SIDECAR_HOST (127.0.0.1): keep it private, only
 *   the Go server should reach it.
 * - POCKETBASE_URL (http://127.0.0.1:8090): the Go server.
 * - COLLABORATION_MAX_CLIENTS_PER_DOCUMENT, RATE_LIMITER_COLLABORATION_REQUESTS
 *   and RATE_LIMITER_DURATION_WINDOW: connection limits, read through
 *   server/env.ts, whose other checks the sidecar skips.
 *
 * Collaboration: the web app is unchanged. It connects to /collaboration/<room>
 * on Outline's origin with the collaborationToken from auth.info, the Go server
 * proxies the WebSocket here, and the extensions in extensions/ do what
 * server/collaboration did through the Go server's internal routes
 * (pocketbase/internal/collab). Without Redis there is one sidecar process, and
 * the editors of a room are tracked in memory until the room is saved.
 *
 * Imports and language detection run on a worker thread (worker.ts), so that
 * a large file does not hold up collaboration, as the Node server runs them in
 * its worker process.
 *
 * Conversion API: every route is POST /<route> with a JSON body and the secret
 * as a bearer token. It answers 200 with a JSON object, or an error status with
 * {error, message} (400 validation_error for bad input). Content is ProseMirror
 * JSON and state is base64-encoded Y.js. The routes are listed in Api.
 * GET /_health answers {ok: true} without the secret.
 *
 * Tests run without a database, which also checks that nothing the sidecar
 * imports needs one: yarn vitest run --project server-sidecar.
 */
import { toError } from "@shared/utils/error";
import { Environment } from "@server/env";
import Logger from "@server/logging/Logger";
import { ShutdownHelper, ShutdownOrder } from "@server/utils/ShutdownHelper";
import { readEnv } from "./env";
import { createSidecar } from "./server";

// The server's configuration check requires a database, Redis and URLs that
// the sidecar does not use. It runs on the next tick, after this module.
Environment.validateOnStart = false;

/**
 * Entry point of the collaboration sidecar: `node build/server/sidecar`.
 */
async function main() {
  const config = readEnv();
  const sidecar = createSidecar(config);

  await new Promise<void>((resolve) =>
    sidecar.server.listen(config.port, config.host, resolve)
  );
  Logger.info(
    "lifecycle",
    `Collaboration sidecar listening on http://${config.host}:${config.port}, using ${config.serverUrl}`
  );

  ShutdownHelper.add("collaboration", ShutdownOrder.normal, () =>
    sidecar.close()
  );
  process.once("SIGTERM", () => ShutdownHelper.execute());
  process.once("SIGINT", () => ShutdownHelper.execute());
}

main().catch((err) => {
  console.error(toError(err).message);
  process.exit(1);
});
