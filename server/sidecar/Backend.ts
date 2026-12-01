import type { ProsemirrorData } from "@shared/types";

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
  /** The id of the collection the document is in, if any. */
  collectionId?: string;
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
  editorVersion: string | null;
  /** Whether the last connection to the document left. */
  done: boolean;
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
   * @param token The session or collaboration token.
   * @param documentId The id of the document.
   * @param host The hostname the connection came to.
   * @returns The user and their access.
   * @throws {BackendError} If the token or access is refused.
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
   * @param documentId The id of the document.
   * @returns The stored document.
   */
  load(documentId: string) {
    return this.post<StoredDocument>("collaboration.load", { documentId });
  }

  /**
   * Saves the first collaborative state of a document, unless it has state.
   *
   * @param documentId The id of the document.
   * @param stateGeneration The generation the state is for.
   * @param state The state, base64 encoded.
   * @returns Whether the state was saved, and if not, the state the document
   * has now, which the room must use instead.
   */
  initialize(documentId: string, stateGeneration: number, state: string) {
    return this.post<{
      initialized: boolean;
      state?: string;
      stateGeneration: number;
    }>("collaboration.initialize", { documentId, stateGeneration, state });
  }

  /**
   * Saves a collaborative snapshot.
   *
   * @param request The snapshot and its editors.
   * @returns Whether clients must reconnect to a new state generation.
   */
  store(request: StoreRequest) {
    return this.post<{ reset: boolean }>("collaboration.store", request);
  }

  /**
   * Marks a user as editing a document.
   *
   * @param documentId The id of the document.
   * @param userId The id of the user.
   */
  async view(documentId: string, userId: string) {
    await this.post("collaboration.view", { documentId, userId });
  }

  private async post<T>(route: string, body: unknown): Promise<T> {
    const res = await fetch(`${this.serverUrl}/internal/${route}`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${this.secret}`,
      },
      body: JSON.stringify(body),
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
