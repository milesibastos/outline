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
import { stateToYDoc } from "../content";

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
   * @param documentId The id of the document that changed.
   * @returns The number of rooms that were open for the document.
   */
  async reload(documentId: string): Promise<number> {
    const loaded = Array.from(this.instance?.documents ?? []).filter(
      ([documentName]) =>
        parseDocumentName(documentName)?.documentId === documentId
    );
    if (!loaded.length) {
      return 0;
    }

    const stored = await this.backend.load(documentId);
    const storedDoc = stored.state ? stateToYDoc(stored.state) : undefined;

    try {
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

        if (!storedDoc) {
          Logger.warn(`Document ${documentId} has no state in database`);
          continue;
        }

        const update = Y.encodeStateAsUpdate(
          storedDoc,
          Y.encodeStateVector(document)
        );
        Y.applyUpdate(document, update);
        Logger.info("multiplayer", `Applied API update to document`, {
          documentId,
          updateSize: update.length,
        });
      }
    } finally {
      storedDoc?.destroy();
    }
    return loaded.length;
  }
}
