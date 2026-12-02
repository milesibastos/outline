import type {
  Extension,
  onChangePayload,
  onDisconnectPayload,
} from "@hocuspocus/server";
import { parseDocumentName } from "@shared/collaboration/documentName";
import { toError } from "@shared/utils/error";
import { Minute } from "@shared/utils/time";
import Logger from "@server/logging/Logger";
import type { Backend } from "../Backend";
import type { SidecarContext } from "../types";

/**
 * Marks users as editing a document when they change it, at most once a
 * minute per connection. The counterpart of
 * server/collaboration/ViewsExtension.
 */
export class ViewsExtension implements Extension {
  /** When each connection last recorded a view. */
  private lastViewBySocket = new Map<string, number>();

  constructor(private backend: Backend) {}

  async onChange({ documentName, context, socketId }: onChangePayload) {
    const userId = (context as SidecarContext | undefined)?.user?.id;
    const documentId = parseDocumentName(documentName)?.documentId;
    if (!userId || !documentId) {
      return;
    }

    const last = this.lastViewBySocket.get(socketId);
    if (last && Date.now() - last <= Minute.ms) {
      return;
    }
    this.lastViewBySocket.set(socketId, Date.now());

    try {
      await this.backend.view(documentId, userId);
    } catch (err) {
      Logger.warn("Unable to record document view", {
        documentId,
        userId,
        message: toError(err).message,
      });
    }
  }

  async onDisconnect({ socketId }: onDisconnectPayload) {
    this.lastViewBySocket.delete(socketId);
  }
}
