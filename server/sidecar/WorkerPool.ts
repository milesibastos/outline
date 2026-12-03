import { Worker } from "node:worker_threads";
import { toError } from "@shared/utils/error";
import Logger from "@server/logging/Logger";
import type {
  TaskName,
  TaskRequest,
  TaskResponse,
  TaskRunner,
  tasks,
} from "./tasks";

/** An error a task threw, with its HTTP status and Outline's error id. */
class TaskError extends Error {
  constructor(
    message: string,
    public status?: number,
    public id?: string
  ) {
    super(message);
  }
}

/**
 * Runs tasks in a worker thread, started when the first task arrives and
 * again after it exits. Tasks are queued on the worker, which runs one at a
 * time like the Node server's worker process.
 */
export class WorkerPool implements TaskRunner {
  /**
   * @param filename the worker's script, which calls serveTasks.
   * @param options options for the Worker, such as eval in tests.
   */
  constructor(
    private filename: string,
    private options: ConstructorParameters<typeof Worker>[1] = {}
  ) {}

  run<K extends TaskName>(
    name: K,
    ...args: Parameters<(typeof tasks)[K]>
  ): Promise<Awaited<ReturnType<(typeof tasks)[K]>>> {
    const worker = this.start();
    const id = this.nextId++;
    return new Promise((resolve, reject) => {
      this.pending.set(id, {
        resolve: (value) =>
          resolve(value as Awaited<ReturnType<(typeof tasks)[K]>>),
        reject,
      });
      worker.postMessage({ id, name, args } satisfies TaskRequest);
    });
  }

  /** Stops the worker, failing the tasks it has not answered. */
  async close() {
    const worker = this.worker;
    this.worker = undefined;
    await worker?.terminate();
  }

  private start(): Worker {
    if (this.worker) {
      return this.worker;
    }
    const worker = new Worker(this.filename, this.options);
    worker.unref();
    worker.on("message", ({ id, result, error }: TaskResponse) => {
      const task = this.pending.get(id);
      this.pending.delete(id);
      if (error) {
        task?.reject(new TaskError(error.message, error.status, error.errorId));
      } else {
        task?.resolve(result);
      }
    });
    worker.on("error", (err) => {
      Logger.error("Sidecar worker failed", toError(err));
    });
    worker.on("exit", (code) => {
      if (this.worker === worker) {
        this.worker = undefined;
      }
      const failed = Array.from(this.pending.values());
      this.pending.clear();
      for (const task of failed) {
        task.reject(new Error(`The worker exited with code ${code}`));
      }
    });
    this.worker = worker;
    return worker;
  }

  private worker?: Worker;

  private nextId = 0;

  private pending = new Map<
    number,
    { resolve: (value: unknown) => void; reject: (error: Error) => void }
  >();
}
