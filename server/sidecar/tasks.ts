import type { MessagePort } from "node:worker_threads";
import type { ProsemirrorData } from "@shared/types";
import { toError } from "@shared/utils/error";
import type { NotionPage } from "plugins/notion/server/utils/NotionConverter";
import { NotionConverter } from "plugins/notion/server/utils/NotionConverter";
import {
  convertDocument,
  convertImport,
  detectLanguage,
  serializeImport,
} from "./content";

/**
 * The conversions that run in a worker thread rather than on the event loop
 * that serves collaboration, as the Node server runs them in its worker
 * process: importing files and detecting a document's language.
 */
export const tasks = {
  convertImport,
  convertDocument,
  serializeImport,
  detectLanguage,
  notionToProsemirror: (blocks: NotionPage["children"]): ProsemirrorData =>
    NotionConverter.page({ children: blocks } as NotionPage),
};

/** The names of the tasks. */
export type TaskName = keyof typeof tasks;

/** Runs tasks, in a worker thread or, in tests, in process. */
export interface TaskRunner {
  run<K extends TaskName>(
    name: K,
    ...args: Parameters<(typeof tasks)[K]>
  ): Promise<Awaited<ReturnType<(typeof tasks)[K]>>>;
}

/** Runs tasks on the calling thread. */
export const inProcess: TaskRunner = {
  run: async (name, ...args) =>
    // @ts-expect-error the arguments match the task by the signature of run.
    tasks[name](...args),
};

/** A task sent to a worker. */
export interface TaskRequest {
  id: number;
  name: TaskName;
  args: unknown[];
}

/** A worker's answer to a task. */
export interface TaskResponse {
  id: number;
  result?: unknown;
  /** The error the task threw, with the HTTP status and Outline's error id. */
  error?: { message: string; status?: number; errorId?: string };
}

/**
 * Answers the tasks sent to a port, the worker's half of WorkerPool.
 *
 * @param port the port tasks arrive on.
 */
export function serveTasks(port: MessagePort) {
  port.on("message", async ({ id, name, args }: TaskRequest) => {
    let response: TaskResponse;
    try {
      // A Buffer arrives as a Uint8Array.
      const values = args.map((arg) =>
        arg instanceof Uint8Array
          ? Buffer.from(arg.buffer, arg.byteOffset, arg.byteLength)
          : arg
      );
      // @ts-expect-error the pool sends the arguments of the task.
      response = { id, result: await tasks[name](...values) };
    } catch (err) {
      const error = toError(err) as Error & { status?: number; id?: string };
      response = {
        id,
        error: {
          message: error.message,
          status: error.status,
          errorId: error.id,
        },
      };
    }
    port.postMessage(response);
  });
}
