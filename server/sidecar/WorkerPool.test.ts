import { MessageChannel } from "node:worker_threads";
import { WorkerPool } from "./WorkerPool";
import type { TaskResponse } from "./tasks";
import { serveTasks } from "./tasks";

/**
 * A worker that answers other tasks with their name and first argument, fails
 * convertImport with a status, and exits on serializeImport.
 */
const fakeWorker = `
const { parentPort } = require("node:worker_threads");
parentPort.on("message", ({ id, name, args }) => {
  if (name === "serializeImport") process.exit(3);
  if (name === "convertImport") {
    parentPort.postMessage({ id, error: { message: "Nope", status: 400, errorId: "import_error" } });
    return;
  }
  parentPort.postMessage({ id, result: { name, first: args[0] } });
});
`;

describe("WorkerPool", () => {
  let pool: WorkerPool;

  beforeEach(() => {
    pool = new WorkerPool(fakeWorker, { eval: true });
  });

  afterEach(() => pool.close());

  it("runs tasks on the worker", async () => {
    const results = await Promise.all([
      pool.run("notionToProsemirror", []),
      pool.run("convertDocument", "eA==", "a.md", "text/markdown", {
        extractTitle: true,
      }),
    ]);
    expect(results).toEqual([
      { name: "notionToProsemirror", first: [] },
      { name: "convertDocument", first: "eA==" },
    ]);
  });

  it("keeps the status and id of a task's error", async () => {
    await expect(
      pool.run("convertImport", "", "a.md", "text/markdown")
    ).rejects.toMatchObject({
      message: "Nope",
      status: 400,
      id: "import_error",
    });
  });

  it("fails the pending tasks when the worker exits, and starts it again", async () => {
    await expect(
      pool.run("serializeImport", { type: "doc" }, "Title")
    ).rejects.toThrow("The worker exited with code 3");
    await expect(pool.run("notionToProsemirror", [])).resolves.toEqual({
      name: "notionToProsemirror",
      first: [],
    });
  });
});

describe("serveTasks", () => {
  const call = (name: string, args: unknown[]) => {
    const { port1, port2 } = new MessageChannel();
    serveTasks(port1);
    return new Promise<TaskResponse>((resolve) => {
      port2.once("message", (response: TaskResponse) => {
        port1.close();
        resolve(response);
      });
      port2.postMessage({ id: 7, name, args });
    });
  };

  it("answers with the result of the task", async () => {
    const response = await call("convertImport", [
      Buffer.from("# Notes\n\nHello").toString("base64"),
      "notes.md",
      "text/markdown",
    ]);
    expect(response.id).toEqual(7);
    expect(response.result).toMatchObject({ title: "Notes" });
  });

  it("answers with the error of the task", async () => {
    const response = await call("convertImport", [
      "",
      "file.exe",
      "executable/zip",
    ]);
    expect(response).toEqual({
      id: 7,
      error: {
        message: "File type executable/zip not supported",
        status: 400,
        errorId: "import_error",
      },
    });
  });
});
