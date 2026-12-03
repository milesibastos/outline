import type {
  Extension,
  Hocuspocus,
  connectedPayload,
  onConfigurePayload,
  onDisconnectPayload,
} from "@hocuspocus/server";
import { parseDocumentName } from "@shared/collaboration/documentName";
import { toError } from "@shared/utils/error";
import { Second } from "@shared/utils/time";
import Logger from "@server/logging/Logger";
import type { Backend } from "../Backend";

/**
 * Records which documents have a collaboration session open, so that
 * background work on the Go server, such as flattening state, waits until
 * nobody has the document open. The counterpart of
 * server/collaboration/SessionExtension, with the records kept by the Go
 * server rather than in Redis: a record expires 90 seconds after it was last
 * refreshed, and the documents of open rooms are refreshed every 30 seconds.
 * Only authenticated connections count.
 */
export class SessionExtension implements Extension {
  constructor(private backend: Backend) {}

  /**
   * Keep the instance, and start refreshing the sessions of open rooms.
   *
   * @param data the configure payload.
   * @returns a promise resolving once configured.
   */
  async onConfigure({ instance }: onConfigurePayload) {
    this.instance = instance;
    this.refreshInterval ??= setInterval(
      this.handleRefreshInterval,
      SessionExtension.refreshInterval
    ).unref();
  }

  /**
   * Record the session of an authenticated connection.
   *
   * @param data the connected payload.
   * @returns a promise resolving when the session is recorded.
   */
  async connected({ documentName }: connectedPayload) {
    const { documentId } = parseDocumentName(documentName) ?? {};
    if (documentId) {
      await this.record([documentId], true);
    }
  }

  /**
   * End the session when the last connection to the document leaves. The Go
   * server is told without waiting for its answer: Hocuspocus stores and
   * unloads the room only once this hook resolves.
   *
   * @param data the disconnect payload.
   * @returns a promise resolving once the session's end is reported.
   */
  async onDisconnect({ documentName, clientsCount }: onDisconnectPayload) {
    const { documentId } = parseDocumentName(documentName) ?? {};
    if (clientsCount > 0 || !documentId) {
      return;
    }

    // A room of another state generation can be open for the same document.
    if (this.loadedDocumentIds(documentName).has(documentId)) {
      return;
    }
    void this.record([documentId], false);
  }

  /**
   * Stop refreshing sessions.
   *
   * @returns a promise resolving once stopped.
   */
  async onDestroy() {
    clearInterval(this.refreshInterval);
    this.refreshInterval = undefined;
  }

  /** How often the sessions of loaded documents are refreshed, in milliseconds. */
  private static refreshInterval = 30 * Second.ms;

  private instance?: Hocuspocus;

  private refreshInterval?: ReturnType<typeof setInterval>;

  private handleRefreshInterval = () => {
    void this.record(Array.from(this.loadedDocumentIds()), true);
  };

  /**
   * The IDs of the documents loaded with connections.
   *
   * @param exceptName the name of a room to leave out.
   * @returns the document IDs.
   */
  private loadedDocumentIds(exceptName?: string): Set<string> {
    const documentIds = new Set<string>();

    for (const [name, document] of this.instance?.documents ?? []) {
      const { documentId } = parseDocumentName(name) ?? {};
      if (
        documentId &&
        name !== exceptName &&
        document.getConnectionsCount() > 0
      ) {
        documentIds.add(documentId);
      }
    }

    return documentIds;
  }

  /**
   * Records or refreshes the sessions of documents, or ends them.
   *
   * @param documentIds the documents.
   * @param open whether the documents are open.
   */
  private async record(documentIds: string[], open: boolean) {
    if (!documentIds.length) {
      return;
    }
    try {
      await this.backend.sessions(documentIds, open);
    } catch (err) {
      Logger.warn("Unable to record collaboration sessions", {
        message: toError(err).message,
      });
    }
  }
}
