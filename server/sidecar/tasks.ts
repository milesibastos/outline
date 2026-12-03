import type { MessagePort } from "node:worker_threads";
import type { ProsemirrorData } from "@shared/types";
import { toError } from "@shared/utils/error";
import type { NotionPage } from "plugins/notion/server/utils/NotionConverter";
import { NotionConverter } from "plugins/notion/server/utils/NotionConverter";
import type { ConvertOptions } from "./content";
import { convertDocument, convertImport, serializeImport } from "./content";

/**
 * The conversions that run in a worker thread rather than on the event loop
 * that serves collaboration, as the Node server runs imports in its worker
 * process. Files travel base64 encoded and are decoded in the worker.
 */
export const tasks = {
  convertImport: (data: string, fileName: string, mimeType: string) =>
    convertImport(Buffer.from(data, "base64"), fileName, mimeType),
  convertDocument: (
    data: string,
    fileName: string,
    mimeType: string,
    options: ConvertOptions
  ) =>
    convertDocument(Buffer.from(data, "base64"), fileName, mimeType, options),
  serializeImport,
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
      // @ts-expect-error the pool sends the arguments of the task.
      response = { id, result: await tasks[name](...args) };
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
    try {
      port.postMessage(response);
    } catch (err) {
      // A result that cannot be cloned fails its task, not the worker and the
      // other tasks it has.
      port.postMessage({
        id,
        error: { message: toError(err).message },
      } satisfies TaskResponse);
    }
  });
}
