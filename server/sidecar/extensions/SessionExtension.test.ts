import type { Hocuspocus } from "@hocuspocus/server";
import type { Backend } from "../Backend";
import { SessionExtension } from "./SessionExtension";

describe("SessionExtension", () => {
  const configure = async (rooms: Record<string, number>) => {
    const sessions = vi.fn(async () => undefined);
    const instance = {
      documents: new Map(
        Object.entries(rooms).map(([name, count]) => [
          name,
          { getConnectionsCount: () => count },
        ])
      ),
    } as unknown as Hocuspocus;
    const extension = new SessionExtension({ sessions } as unknown as Backend);
    await extension.onConfigure({ instance } as never);
    return { extension, sessions };
  };

  it("records the session of an authenticated connection", async () => {
    const { extension, sessions } = await configure({});
    await extension.connected({ documentName: "document.one.2" } as never);
    expect(sessions).toHaveBeenCalledWith(["one"], true);
    await extension.onDestroy();
  });

  it("ends the session when the last connection leaves", async () => {
    const { extension, sessions } = await configure({ "document.one": 0 });
    await extension.onDisconnect({
      documentName: "document.one",
      clientsCount: 1,
    } as never);
    expect(sessions).not.toHaveBeenCalled();

    await extension.onDisconnect({
      documentName: "document.one",
      clientsCount: 0,
    } as never);
    expect(sessions).toHaveBeenCalledWith(["one"], false);
    await extension.onDestroy();
  });

  it("keeps the session while a room of another generation is open", async () => {
    const { extension, sessions } = await configure({
      "document.one": 0,
      "document.one.1": 1,
    });
    await extension.onDisconnect({
      documentName: "document.one",
      clientsCount: 0,
    } as never);
    expect(sessions).not.toHaveBeenCalled();
    await extension.onDestroy();
  });

  it("refreshes the sessions of open rooms", async () => {
    vi.useFakeTimers();
    try {
      const { extension, sessions } = await configure({
        "document.one": 1,
        "document.two": 0,
      });
      vi.advanceTimersByTime(30_000);
      expect(sessions).toHaveBeenCalledWith(["one"], true);
      await extension.onDestroy();
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not fail when the Go server cannot be reached", async () => {
    const extension = new SessionExtension({
      sessions: async () => {
        throw new Error("unreachable");
      },
    } as unknown as Backend);
    await expect(
      extension.connected({ documentName: "document.one" } as never)
    ).resolves.toBeUndefined();
  });
});
