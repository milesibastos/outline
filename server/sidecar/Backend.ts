import type { ProsemirrorData } from "@shared/types";
import { Second } from "@shared/utils/time";

/** A user as the Go server describes the owner of a connection. */
export interface BackendUser {
  id: string;
  name: string;
  teamId: string;
}

/** The result of authenticating a connection. */
export interface Authentication {
  user: BackendUser;
  /** The canonical id of the document. */
  documentId: string;
  /** The current generation of the document's collaborative state. */
  stateGeneration: number;
  /** Whether the user may only read the document. */
  readOnly: boolean;
  /** When the token expires, as an ISO 8601 string. */
  expiresAt?: string;
}

/** A stored document, as a room is built from it. */
export interface StoredDocument {
  /** The collaborative state, base64 encoded, or empty. */
  state: string;
  /** The content, only sent when there is no state. */
  content?: ProsemirrorData | null;
  /** The Markdown text, only sent when there is no state. */
  text?: string;
  /**
   * A fingerprint of the content and text, only sent when there is no state,
   * which initialize checks to refuse state built from content since changed.
   */
  source?: string;
  stateGeneration: number;
}

/** A collaborative save. */
export interface StoreRequest {
  documentId: string;
  stateGeneration: number;
  /** The collaborative state, base64 encoded. */
  state: string;
  content: ProsemirrorData;
  /** The content as Markdown, which the search index is built from. */
  text: string;
  /** Whether the state was rebuilt without history, starting a new generation. */
  flattened: boolean;
  /** The users who edited since the last save, with the last editor last. */
  collaboratorIds: string[];
  /**
   * The users the editor recorded in the state. They become collaborators but,
   * as clients write them, never the last editor.
   */
  permanentUserIds: string[];
  editorVersion: string | null;
  /** Whether the last connection to the document left. */
  done: boolean;
}

/**
 * An access change to narrow: its group and collection, and the users and
 * documents of the open connections.
 */
export interface ScopeRequest {
  groupId?: string;
  userIds: string[];
  collectionId?: string;
  documentIds: string[];
}

/** A refusal from the Go server. */
export class BackendError extends Error {
  constructor(
    /** The HTTP status. */
    public status: number,

    /** Outline's error id, such as authentication_required. */
    public id: string,
    message: string
  ) {
    super(message);
    this.name = "BackendError";
  }
}

/**
 * Client for the Go server's internal collaboration routes, which hold every
 * permission rule and database write the sidecar needs. See
 * pocketbase/internal/collab.
 */
export class Backend {
  constructor(
    private serverUrl: string,
    private secret: string
  ) {}

  /**
   * Verifies a connection's token and what its user may do with a document.
   *
   * @param token the session or collaboration token.
   * @param documentId the id of the document.
   * @param host the hostname the connection came to.
   * @returns the user and their access.
   * @throws {BackendError} if the token or access is refused.
   */
  authenticate(token: string, documentId: string, host: string) {
    return this.post<Authentication>("collaboration.authenticate", {
      token,
      documentId,
      host,
    });
  }

  /**
   * Loads what a room is built from.
   *
   * @param documentId the id of the document.
   * @returns the stored document.
   */
  load(documentId: string) {
    return this.post<StoredDocument>("collaboration.load", { documentId });
  }

  /**
   * Saves the first collaborative state of a document, unless it has state
   * or its content changed since it was loaded.
   *
   * @param documentId the id of the document.
   * @param stateGeneration the generation the state is for.
   * @param state the state, base64 encoded.
   * @param source the fingerprint load returned with the content the state
   * was built from.
   * @returns whether the state was saved, and if not, the state the document
   * has now, which the room must use instead, or an empty state when the
   * content changed and the state must be built again.
   */
  initialize(
    documentId: string,
    stateGeneration: number,
    state: string,
    source?: string
  ) {
    return this.post<{
      initialized: boolean;
      state?: string;
      stateGeneration: number;
    }>("collaboration.initialize", {
      documentId,
      stateGeneration,
      state,
      source,
    });
  }

  /**
   * Saves a collaborative snapshot.
   *
   * @param request the snapshot and its editors.
   * @returns whether clients must reconnect to a new state generation.
   */
  store(request: StoreRequest) {
    return this.post<{ reset: boolean }>("collaboration.store", request);
  }

  /**
   * Marks a user as editing a document.
   *
   * @param documentId the id of the document.
   * @param userId the id of the user.
   */
  async view(documentId: string, userId: string) {
    await this.post("collaboration.view", { documentId, userId });
  }

  /**
   * Records or refreshes the collaboration sessions of documents, or ends
   * them when their last connection closed.
   *
   * @param documentIds the ids of the documents.
   * @param open whether the documents have connections.
   */
  async sessions(documentIds: string[], open: boolean) {
    await this.post("collaboration.sessions", { documentIds, open });
  }

  /**
   * Narrows the connections of an access change, as the Node server does with
   * the database.
   *
   * @param scope the group and collection of the change, and the users and
   * documents of the open connections.
   * @returns the users among userIds who are members of the group, and the
   * documents among documentIds that are in the collection. Without a group
   * or collection, the ids are returned unchanged.
   */
  scope(scope: ScopeRequest) {
    return this.post<{ userIds: string[]; documentIds: string[] }>(
      "collaboration.scope",
      scope
    );
  }

  private async post<T>(route: string, body: unknown): Promise<T> {
    const res = await fetch(`${this.serverUrl}/internal/${route}`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${this.secret}`,
      },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(requestTimeout),
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new BackendError(
        res.status,
        data.error ?? "internal_error",
        data.message ?? `${route} failed with status ${res.status}`
      );
    }
    return data as T;
  }
}

/** How long a request to the Go server may take, as in its content client. */
const requestTimeout = 30 * Second.ms;
