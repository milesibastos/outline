import { parentPort } from "node:worker_threads";
import { Environment } from "@server/env";
import { serveTasks } from "./tasks";

// As in index.ts: the server's configuration check needs a database the
// sidecar does not use.
Environment.validateOnStart = false;

if (parentPort) {
  serveTasks(parentPort);
}
