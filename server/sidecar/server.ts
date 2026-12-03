import http from "node:http";
import path from "node:path";
import { Throttle } from "@hocuspocus/extension-throttle";
import { Server } from "@hocuspocus/server";
import WebSocket from "ws";
import { DocumentValidation } from "@shared/validations";
import AwarenessIdentityExtension from "@server/collaboration/AwarenessIdentityExtension";
import { ConnectionLimitExtension } from "@server/collaboration/ConnectionLimitExtension";
import { EditorVersionExtension } from "@server/collaboration/EditorVersionExtension";
import LoggerExtension from "@server/collaboration/LoggerExtension";
import env from "@server/env";
import Logger from "@server/logging/Logger";
import onupgrade, { rejectUpgrade } from "@server/onupgrade";
import { Api } from "./Api";
import { Backend } from "./Backend";
import type { SidecarEnv } from "./env";
import { APIUpdateExtension } from "./extensions/APIUpdateExtension";
import { AuthenticationExtension } from "./extensions/AuthenticationExtension";
import { PersistenceExtension } from "./extensions/PersistenceExtension";
import { SessionExtension } from "./extensions/SessionExtension";
import { ViewsExtension } from "./extensions/ViewsExtension";
import { WorkerPool } from "./WorkerPool";

/** The path collaboration connections arrive on, as on the Node server. */
const collaborationPath = "/collaboration";

/**
 * Creates the sidecar: an HTTP server that runs Hocuspocus for connections to
 * /collaboration/<room> and the conversion API for everything else. It holds
 * no data of its own; the Go server authorizes connections and stores
 * documents.
 *
 * @param config the sidecar's settings.
 * @returns the HTTP server, not yet listening, and a function that stops it.
 */
export function createSidecar(config: SidecarEnv) {
  const backend = new Backend(config.serverUrl, config.secret);
  const authentication = new AuthenticationExtension(backend);
  const apiUpdates = new APIUpdateExtension(backend);
  const persistence = new PersistenceExtension(backend);

  const hocuspocus = Server.configure({
    debounce: 3000,
    timeout: 30000,
    maxDebounce: 10000,
    extensions: [
      new Throttle({
        throttle: env.RATE_LIMITER_COLLABORATION_REQUESTS,
        consideredSeconds: env.RATE_LIMITER_DURATION_WINDOW,

        // Ban time is defined in minutes
        banTime: 5,
      }),
      new ConnectionLimitExtension(),
      new EditorVersionExtension(),
      authentication,
      new AwarenessIdentityExtension(),
      persistence,
      new SessionExtension(backend),
      apiUpdates,
      new ViewsExtension(backend),
      new LoggerExtension(),
    ],
  });

  const worker = new WorkerPool(path.join(__dirname, "worker.js"));
  const api = new Api(config.secret, authentication, apiUpdates, worker);
  const server = http.createServer((req, res) => void api.handle(req, res));
  const wss = new WebSocket.Server({
    noServer: true,
    maxPayload: DocumentValidation.maxStateLength,
  });

  // Exceeding maxPayload is reported here and on the client, and must not crash.
  wss.on("error", (error) => {
    Logger.warn("WebSocket server error", { message: error.message });
  });

  onupgrade(server);
  server.on("upgrade", (req, socket, head) => {
    const documentName = new URL(req.url ?? "/", "http://localhost").pathname
      .slice(collaborationPath.length)
      .split("/")
      .pop();

    if (!req.url?.startsWith(collaborationPath) || !documentName) {
      rejectUpgrade(socket);
      return;
    }

    wss.handleUpgrade(req, socket, head, (client) => {
      client.on("error", (error) => {
        Logger.warn("Websocket error", {
          message: error.message,
          documentName,
        });
      });
      hocuspocus.handleConnection(client, req, documentName);
    });
  });

  return {
    server,
    /** Stops accepting connections and saves every open room. */
    async close() {
      const closed = Array.from(
        wss.clients,
        (client) =>
          new Promise<void>((resolve) => client.once("close", () => resolve()))
      );
      wss.clients.forEach((client) => client.terminate());

      // Closing the last connection of a room starts its save, which must
      // finish before the process exits.
      await Promise.all(closed);
      await new Promise<void>((resolve) => setImmediate(resolve));
      await persistence.flush();
      await hocuspocus.destroy();
      await new Promise<void>((resolve) => server.close(() => resolve()));
      await worker.close();
    },
  };
}
