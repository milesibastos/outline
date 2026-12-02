/** A handler of a live update. */
type Handler = (data: any) => void; // oxlint-disable-line @typescript-eslint/no-explicit-any

/** A handler of every live update, with its name. */
type AnyHandler = (event: string, data: any) => void; // oxlint-disable-line @typescript-eslint/no-explicit-any

/** The PocketBase realtime topic the Go server sends live updates on. */
const Topic = "outline";

/** The body of a refused subscription. */
interface SubscriptionError {
  /** Outline's error id, absent from PocketBase's own errors. */
  error?: string;
  message?: string;
}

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
export class PocketBaseRealtime {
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
      void this.subscribe(source, clientId);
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

    // The connection's error and its failed subscription can both ask for a
    // retry: replace a waiting one rather than open two connections.
    clearTimeout(this.retryTimer);
    this.source?.close();
    this.retryTimer = setTimeout(() => this.connect(), this.retryDelay);
    this.retryDelay = Math.min(this.retryDelay * 2, 30000);
  }

  private async subscribe(source: EventSource, clientId: string) {
    const res = await fetch(this.url, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ clientId, subscriptions: [Topic] }),
    }).catch(() => null);
    const body: SubscriptionError =
      res && !res.ok ? await res.json().catch(() => ({})) : {};

    // The connection was closed or replaced while subscribing, so the answer
    // no longer applies to it.
    if (
      this.closed ||
      source !== this.source ||
      source.readyState === EventSource.CLOSED
    ) {
      return;
    }

    if (res?.ok) {
      this.disconnected = false;
      this.retryDelay = 1000;
      this.emit("authenticated", true);
      return;
    }

    // Only Outline's error refuses the session, which is final. A network
    // failure, a client id PocketBase no longer knows or a server error
    // drops this connection and tries again.
    if (!res || typeof body.error !== "string") {
      this.disconnected = true;
      this.retry();
      return;
    }

    this.emit("unauthorized", {
      message: body.message ?? res.statusText,
      id: body.error,
    });
    this.close();
  }
}
