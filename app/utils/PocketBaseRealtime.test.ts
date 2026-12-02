import { PocketBaseRealtime } from "./PocketBaseRealtime";

/** An EventSource that the test drives. */
class FakeEventSource {
  static CLOSED = 2;
  static instances: FakeEventSource[] = [];

  readyState = 0;
  onerror: (() => void) | null = null;
  private listeners = new Map<string, (event: MessageEvent<string>) => void>();

  constructor(
    public url: string,
    public options: EventSourceInit
  ) {
    FakeEventSource.instances.push(this);
  }

  addEventListener(name: string, fn: (event: MessageEvent<string>) => void) {
    this.listeners.set(name, fn);
  }

  close() {
    this.readyState = FakeEventSource.CLOSED;
  }

  send(name: string, data: unknown) {
    this.listeners.get(name)?.({
      data: JSON.stringify(data),
    } as MessageEvent<string>);
  }
}

const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

describe("PocketBaseRealtime", () => {
  beforeEach(() => {
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("should subscribe each connection to the outline topic", async () => {
    const fetch = vi
      .fn()
      .mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetch);
    const realtime = new PocketBaseRealtime();
    const authenticated = vi.fn();
    realtime.on("authenticated", authenticated);

    const source = FakeEventSource.instances[0];
    expect(source.url).toBe("/api/realtime");
    expect(source.options.withCredentials).toBe(true);

    source.send("PB_CONNECT", { clientId: "client" });
    await flush();

    expect(fetch).toHaveBeenCalledWith(
      "/api/realtime",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({
          clientId: "client",
          subscriptions: ["outline"],
        }),
      })
    );
    expect(authenticated).toHaveBeenCalledWith(true);
    expect(realtime.disconnected).toBe(false);
    realtime.close();
  });

  it("should emit live updates to their handlers", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(new Response(null, { status: 204 }))
    );
    const realtime = new PocketBaseRealtime();
    const update = vi.fn();
    const any = vi.fn();
    realtime.on("documents.update", update);
    realtime.onAny(any);

    FakeEventSource.instances[0].send("outline", {
      name: "documents.update",
      data: { id: "doc" },
    });

    expect(update).toHaveBeenCalledWith({ id: "doc" });
    expect(any).toHaveBeenCalledWith("documents.update", { id: "doc" });
    realtime.close();
  });

  it("should report a refused subscription as unauthorized and stop", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(
          JSON.stringify({
            error: "authentication_required",
            message: "Authentication required",
          }),
          { status: 401 }
        )
      )
    );
    const realtime = new PocketBaseRealtime();
    const unauthorized = vi.fn();
    realtime.on("unauthorized", unauthorized);

    const source = FakeEventSource.instances[0];
    source.send("PB_CONNECT", { clientId: "client" });
    await flush();
    await flush();

    expect(unauthorized).toHaveBeenCalledWith({
      message: "Authentication required",
      id: "authentication_required",
    });
    expect(source.readyState).toBe(FakeEventSource.CLOSED);
    expect(realtime.disconnected).toBe(true);
  });

  it("should reconnect when the server refuses the connection", () => {
    vi.useFakeTimers();
    const realtime = new PocketBaseRealtime();
    const source = FakeEventSource.instances[0];
    source.readyState = FakeEventSource.CLOSED;
    source.onerror?.();
    expect(realtime.disconnected).toBe(true);

    vi.advanceTimersByTime(1000);
    expect(FakeEventSource.instances).toHaveLength(2);
    realtime.close();
  });

  it("should retry rather than stop when the subscription fails without Outline's error", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(
          JSON.stringify({
            status: 404,
            message: "Missing or invalid client id.",
            data: {},
          }),
          { status: 404 }
        )
      )
    );
    const realtime = new PocketBaseRealtime();
    const unauthorized = vi.fn();
    realtime.on("unauthorized", unauthorized);

    FakeEventSource.instances[0].send("PB_CONNECT", { clientId: "client" });
    await vi.waitFor(() => expect(FakeEventSource.instances).toHaveLength(2), {
      timeout: 3000,
    });

    expect(unauthorized).not.toHaveBeenCalled();
    expect(FakeEventSource.instances[0].readyState).toBe(
      FakeEventSource.CLOSED
    );
    realtime.close();
  });

  it("should ignore the answer of a subscription closed meanwhile", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(
          JSON.stringify({
            error: "authentication_required",
            message: "Authentication required",
          }),
          { status: 401 }
        )
      )
    );
    const realtime = new PocketBaseRealtime();
    const unauthorized = vi.fn();
    realtime.on("unauthorized", unauthorized);

    FakeEventSource.instances[0].send("PB_CONNECT", { clientId: "client" });
    realtime.close();
    await flush();
    await flush();

    expect(unauthorized).not.toHaveBeenCalled();
  });

  it("should open one connection when both the connection and its subscription fail", async () => {
    let failSubscription: (err: Error) => void = () => undefined;
    vi.stubGlobal(
      "fetch",
      vi.fn().mockReturnValue(
        new Promise((_resolve, reject) => {
          failSubscription = reject;
        })
      )
    );
    vi.useFakeTimers();
    const realtime = new PocketBaseRealtime();
    const source = FakeEventSource.instances[0];
    source.send("PB_CONNECT", { clientId: "client" });

    source.readyState = FakeEventSource.CLOSED;
    source.onerror?.();
    failSubscription(new Error("offline"));
    await vi.advanceTimersByTimeAsync(5000);

    expect(FakeEventSource.instances).toHaveLength(2);
    realtime.close();
  });
});
