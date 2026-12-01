import type {
  Connection,
  Extension,
  afterLoadDocumentPayload,
  onLoadDocumentPayload,
  onStoreDocumentPayload,
} from "@hocuspocus/server";
import * as Y from "yjs";
import { DocumentReset } from "@shared/collaboration/CloseEvents";
import { parseDocumentName } from "@shared/collaboration/documentName";
import { toError } from "@shared/utils/error";
import { DocumentValidation } from "@shared/validations";
import { DocumentConflictError, ValidationError } from "@server/errors";
import Logger from "@server/logging/Logger";
import { ProsemirrorHelper } from "@server/models/helpers/ProsemirrorHelper";
import type { Backend } from "../Backend";
import type { SidecarContext } from "../types";

/**
 * Loads rooms from, and saves them to, the Go server. The counterpart of
 * server/collaboration/PersistenceExtension and documentCollaborativeUpdater,
 * with the database work behind the Go server's internal routes and the
 * editors of a room kept in memory rather than in Redis.
 */
export class PersistenceExtension implements Extension {
  /** The maximum number of times persisting a single document will be retried. */
  private static maxPersistFailures = 5;

  /** The number of times the first state is built before giving up. */
  private static maxInitializeAttempts = 3;

  /** The names of documents that have changed since they were last persisted. */
  private unsavedDocumentNames = new Set<string>();

  /** The number of consecutive persistence failures, keyed by document name. */
  private persistFailureCounts = new Map<string, number>();

  /**
   * The users who edited each room since its last save, in edit order with
   * the last editor last.
   */
  private editors = new WeakMap<Y.Doc, Set<string>>();

  /** The saves in progress, which shutdown waits for. */
  private pendingStores = new Set<Promise<void>>();

  constructor(private backend: Backend) {}

  async onLoadDocument({ documentName, document }: onLoadDocumentPayload) {
    const parts = parseDocumentName(documentName);
    if (!parts) {
      throw ValidationError("Invalid document name");
    }
    const { documentId, stateGeneration } = parts;

    // The field already holds content when the room was loaded before, which
    // must not be imported again.
    if (!document.isEmpty("default")) {
      return;
    }

    const state = await this.loadState(documentId, stateGeneration);

    // Applied to the room itself rather than returned, which Hocuspocus would
    // encode and apply again.
    Y.applyUpdate(document, Buffer.from(state, "base64"));
  }

  /**
   * Track edits and their authenticated origin as they happen, rather than in
   * onChange, which runs behind other extensions in an async chain and may not
   * have recorded a change by the time the room is stored on disconnect.
   *
   * @param data the loaded collaborative document.
   * @returns a promise resolving when tracking is installed.
   */
  async afterLoadDocument({
    documentName,
    document,
  }: afterLoadDocumentPayload) {
    document.on("update", (_update: Uint8Array, origin?: Connection) => {
      this.unsavedDocumentNames.add(documentName);
      const context: SidecarContext | undefined = origin?.context;
      const userId = context?.user?.id;
      if (userId) {
        const editors = this.editors.get(document) ?? new Set<string>();

        // Moves the user to the end.
        editors.delete(userId);
        editors.add(userId);
        this.editors.set(document, editors);
      }
    });
  }

  /**
   * Persist the room with its editors.
   *
   * @param data the document and connection requesting persistence.
   * @returns a promise resolving when the save completes or fails.
   */
  async onStoreDocument(data: onStoreDocumentPayload) {
    const store = this.store(data);
    this.pendingStores.add(store);
    try {
      await store;
    } finally {
      this.pendingStores.delete(store);
    }
  }

  /**
   * Wait for the saves in progress, and for any that start meanwhile.
   *
   * @returns a promise that resolves once no save is in progress.
   */
  async flush() {
    while (this.pendingStores.size) {
      await Promise.allSettled(this.pendingStores);
    }
  }

  /**
   * Returns the state of a document, building and saving its first state from
   * its content when it has none. The first state is saved at once, so that
   * every client merges into the same history even if the room unloads before
   * anyone edits.
   *
   * @param documentId the id of the document.
   * @param stateGeneration the generation of the room.
   * @returns the state, base64 encoded.
   * @throws DocumentReset if the generation of the room is no longer current.
   */
  private async loadState(documentId: string, stateGeneration: number) {
    for (let attempt = 1; ; attempt++) {
      const stored = await this.backend.load(documentId);

      // The generation can change after the connection was accepted. State of
      // another generation must not load into this room.
      if (stored.stateGeneration !== stateGeneration) {
        throw DocumentReset;
      }
      if (stored.state) {
        return stored.state;
      }

      Logger.info(
        "multiplayer",
        `Document ${documentId} is not in state, creating from content`
      );
      const ydoc = ProsemirrorHelper.toYDoc(
        stored.content ?? stored.text ?? ""
      );
      const state = ProsemirrorHelper.toState(ydoc).toString("base64");
      ydoc.destroy();

      const saved = await this.backend.initialize(
        documentId,
        stateGeneration,
        state,
        stored.source
      );
      if (saved.stateGeneration !== stateGeneration) {
        throw DocumentReset;
      }
      if (saved.initialized) {
        return state;
      }
      if (saved.state) {
        return saved.state;
      }

      // The content changed while the state was built, so it must be built
      // again from the current content.
      if (attempt >= PersistenceExtension.maxInitializeAttempts) {
        throw DocumentConflictError(
          `Document ${documentId} kept changing while its state was created`
        );
      }
    }
  }

  private async store({
    document,
    context,
    documentName,
    clientsCount,
    requestParameters,
  }: onStoreDocumentPayload) {
    const parts = parseDocumentName(documentName);

    // Nothing to do if the document hasn't changed since it was last
    // persisted. The flag is cleared before writing so that changes received
    // while persisting schedule another store.
    if (!parts || !this.unsavedDocumentNames.delete(documentName)) {
      return;
    }

    // Everything up to the request runs without yielding, so the room can be
    // read directly. Edits received during the request belong to a later save.
    const editors = [...(this.editors.get(document) ?? [])];
    this.editors.delete(document);

    try {
      const node = ProsemirrorHelper.fromYDoc(document);
      const content = ProsemirrorHelper.toCanonicalJSON(node);

      // Users recorded by the editor's permanent user data, read without
      // PermanentUserData, which would observe the room.
      const permanentUserIds = Array.from(
        document.getMap<unknown>("users").keys()
      );
      let state = Y.encodeStateAsUpdate(document);
      let flattened = false;

      // State over the maximum length can not be saved. Edit history can make
      // the state much larger than the content, so replace it with new state
      // built from the content, which starts a new generation.
      if (state.length > DocumentValidation.maxStateLength) {
        const flat = ProsemirrorHelper.flatten(content);
        if (flat.length <= DocumentValidation.maxStateLength) {
          state = flat;
          flattened = true;
        }
      }

      const { reset } = await this.backend.store({
        documentId: parts.documentId,
        stateGeneration: parts.stateGeneration,
        state: Buffer.from(state).toString("base64"),
        content,
        text: ProsemirrorHelper.toMarkdown(node),
        flattened,
        collaboratorIds: editors,
        permanentUserIds,
        editorVersion: requestParameters.get("editorVersion"),
        done: clientsCount === 0,
      });
      this.persistFailureCounts.delete(documentName);

      // The state in this room is no longer current, clients must discard it
      // and connect to the room of the current generation.
      if (reset) {
        document
          .getConnections()
          .forEach((connection) => connection.close(DocumentReset));
      }
    } catch (err) {
      const failures = (this.persistFailureCounts.get(documentName) ?? 0) + 1;
      const giveUp = failures >= PersistenceExtension.maxPersistFailures;

      if (giveUp) {
        // Stop retrying, the error is unlikely to be transient. Further
        // changes set the flag again and restart the count.
        this.persistFailureCounts.delete(documentName);
      } else {
        // Restore the flag and editors so that a subsequent store retries.
        this.persistFailureCounts.set(documentName, failures);
        this.unsavedDocumentNames.add(documentName);
        const later = this.editors.get(document) ?? new Set<string>();
        this.editors.set(
          document,
          new Set([...editors.filter((id) => !later.has(id)), ...later])
        );
      }

      Logger.error("Unable to persist document", toError(err), {
        documentId: parts.documentId,
        userId: (context as SidecarContext | undefined)?.user?.id,
        failures,
        giveUp,
      });
    }
  }
}
