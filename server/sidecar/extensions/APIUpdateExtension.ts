import type {
  Extension,
  Hocuspocus,
  onConfigurePayload,
  onDestroyPayload,
} from "@hocuspocus/server";
import * as Y from "yjs";
import { DocumentReset } from "@shared/collaboration/CloseEvents";
import { parseDocumentName } from "@shared/collaboration/documentName";
import Logger from "@server/logging/Logger";
import type { Backend } from "../Backend";

/**
 * Brings open rooms up to date with changes the Go server saved outside of
 * collaboration, such as documents.update through the API. The counterpart of
 * server/collaboration/APIUpdateExtension: the Go server calls
 * collaboration.reload instead of publishing to Redis.
 */
export class APIUpdateExtension implements Extension {
  private instance?: Hocuspocus;

  constructor(private backend: Backend) {}

  async onConfigure({ instance }: onConfigurePayload) {
    this.instance = instance;
  }

  async onDestroy(_data: onDestroyPayload) {
    this.instance = undefined;
  }

  /**
   * Merge the stored state of a document into its open rooms. Rooms of an
   * earlier state generation are closed, so their clients connect to the
   * current one.
   *
   * @param documentId the id of the document that changed.
   */
  async reload(documentId: string): Promise<void> {
    const loaded = Array.from(this.instance?.documents ?? []).filter(
      ([documentName]) =>
        parseDocumentName(documentName)?.documentId === documentId
    );
    if (!loaded.length) {
      return;
    }

    const stored = await this.backend.load(documentId);
    const storedState = Buffer.from(stored.state, "base64");

    for (const [documentName, document] of loaded) {
      // A room of an earlier generation has state that must not merge into
      // the current state, so its clients must connect again.
      if (
        parseDocumentName(documentName)?.stateGeneration !==
        stored.stateGeneration
      ) {
        document
          .getConnections()
          .forEach((connection) => connection.close(DocumentReset));
        continue;
      }

      if (!stored.state) {
        Logger.warn(`Document ${documentId} has no state in database`);
        continue;
      }

      const update = Y.diffUpdate(storedState, Y.encodeStateVector(document));
      Y.applyUpdate(document, update);
      Logger.info("multiplayer", `Applied API update to document`, {
        documentId,
        updateSize: update.length,
      });
    }
  }
}
