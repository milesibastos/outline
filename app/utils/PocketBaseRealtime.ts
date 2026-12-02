/** A handler of a live update. */
type Handler = (data: any) => void; // oxlint-disable-line @typescript-eslint/no-explicit-any

/** A handler of every live update, with its name. */
type AnyHandler = (event: string, data: any) => void; // oxlint-disable-line @typescript-eslint/no-explicit-any

/** The PocketBase realtime topic the Go server sends live updates on. */
const Topic = "outline";

/**
 * Live updates from the Go server over PocketBase realtime (server-sent
 * events), with the part of the socket.io client interface that
 * WebsocketProvider uses, so the same handlers serve both servers.
 *
 * The browser's EventSource connects to /api/realtime and reconnects by
 * itself. Each connection gets a client id in a PB_CONNECT event, which is
 * subscribed to the topic with the session cookie. The server answers the
 * subscription the way the websocket answered authentication, so
 * "authenticated" and "unauthorized" are emitted like socket.io's.
 */
export default class PocketBaseRealtime {
  /** Whether the subscription was accepted. */
  public authenticated?: boolean;

  /** Whether the connection is down. */
  public disconnected = true;

  private source: EventSource | null = null;

  private handlers = new Map<string, Set<Handler>>();

  private anyHandlers: AnyHandler[] = [];

  private retryDelay = 1000;

  private retryTimer: ReturnType<typeof setTimeout> | undefined;

  private closed = false;

  /**
   * Opens the connection.
   *
   * @param url the PocketBase realtime endpoint.
   */
  constructor(private url = "/api/realtime") {
    this.connect();
  }

  /**
   * Adds a handler for a live update or a connection event.
   *
   * @param event the name of the event.
   * @param handler the function called with the event's data.
   * @returns this.
   */
  public on(event: string, handler: Handler) {
    let set = this.handlers.get(event);
    if (!set) {
      set = new Set();
      this.handlers.set(event, set);
    }
    set.add(handler);
    return this;
  }

  /**
   * Adds a handler called for every live update.
   *
   * @param handler the function called with each event's name and data.
   * @returns this.
   */
  public onAny(handler: AnyHandler) {
    this.anyHandlers.push(handler);
    return this;
  }

  /** Closes the connection for good. */
  public close() {
    this.closed = true;
    this.disconnected = true;
    clearTimeout(this.retryTimer);
    this.source?.close();
    this.source = null;
  }

  /** Closes the connection for good, as socket.io's disconnect. */
  public disconnect() {
    this.close();
  }

  private emit(event: string, data: unknown) {
    this.anyHandlers.forEach((handler) => handler(event, data));
    this.handlers.get(event)?.forEach((handler) => handler(data));
  }

  private connect() {
    const source = new EventSource(this.url, { withCredentials: true });
    this.source = source;

    source.addEventListener("PB_CONNECT", (event: MessageEvent<string>) => {
      const { clientId } = JSON.parse(event.data) as { clientId: string };
      void this.subscribe(clientId);
    });

    source.addEventListener(Topic, (event: MessageEvent<string>) => {
      const message = JSON.parse(event.data) as { name: string; data: unknown };
      this.emit(message.name, message.data);
    });

    source.onerror = () => {
      this.disconnected = true;
      // EventSource retries a dropped connection by itself, but gives up
      // when the server answers with an error.
      if (source.readyState === EventSource.CLOSED) {
        this.retry();
      }
    };
  }

  private retry() {
    if (this.closed) {
      return;
    }
    this.source?.close();
    this.retryTimer = setTimeout(() => this.connect(), this.retryDelay);
    this.retryDelay = Math.min(this.retryDelay * 2, 30000);
  }

  private async subscribe(clientId: string) {
    const res = await fetch(this.url, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ clientId, subscriptions: [Topic] }),
    }).catch(() => null);

    if (res?.ok) {
      this.disconnected = false;
      this.retryDelay = 1000;
      this.emit("authenticated", true);
      return;
    }
    if (!res) {
      // A network failure: drop this connection and try again.
      this.disconnected = true;
      this.retry();
      return;
    }

    const body = (await res.json().catch(() => ({}))) as {
      error?: string;
      message?: string;
    };
    this.emit("unauthorized", {
      message: body.message ?? res.statusText,
      id: body.error,
    });
    this.close();
  }
}
