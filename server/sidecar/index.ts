/* oxlint-disable no-console */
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
 * See server/sidecar/README.md.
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
