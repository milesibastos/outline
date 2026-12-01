import type {
  Connection,
  Extension,
  Hocuspocus,
  onAuthenticatePayload,
  onConfigurePayload,
  onDestroyPayload,
} from "@hocuspocus/server";
import semver from "semver";
import {
  AuthorizationChanged,
  DocumentReset,
  EditorUpdateError,
} from "@shared/collaboration/CloseEvents";
import {
  buildDocumentName,
  parseDocumentName,
} from "@shared/collaboration/documentName";
import { toError } from "@shared/utils/error";
import { Minute } from "@shared/utils/time";
import Logger from "@server/logging/Logger";
import type { Backend } from "../Backend";
import { BackendError } from "../Backend";
import type { SidecarContext } from "../types";

/** The first editor version that can handle the DocumentReset close event. */
const minimumResetVersion = "17.1.0";

/**
 * Describes which connections are affected by an access change. A connection
 * is closed only when it matches every property provided, so an empty scope
 * matches all of them.
 */
export interface AuthorizationScope {
  /** Restrict to connections belonging to one of these users. */
  userIds?: string[];
  /**
   * Restrict to connections belonging to members of this group. Membership is
   * not known here, so this narrows nothing and the other properties decide.
   */
  groupId?: string;
  /** Restrict to connections for documents in this collection. */
  collectionId?: string;
  /** Restrict to connections for these documents. */
  documentIds?: string[];
}

/**
 * Authorizes connections through the Go server when they are established, and
 * closes them again when the access their user was granted may have changed or
 * their token expires. Clients reconnect on their own, so authorization is
 * only ever decided in one place. The counterpart of
 * server/collaboration/AuthenticationExtension without Redis: the Go server
 * reports access changes over HTTP, see Api.
 */
export class AuthenticationExtension implements Extension {
  constructor(private backend: Backend) {}

  async onAuthenticate({
    connection,
    token,
    documentName,
    requestHeaders,
    requestParameters,
  }: onAuthenticatePayload): Promise<SidecarContext> {
    const parts = parseDocumentName(documentName);
    if (!parts) {
      throw new Error("Invalid document name");
    }
    if (!token) {
      throw new Error("Authentication required");
    }

    let auth;
    try {
      auth = await this.backend.authenticate(
        token,
        parts.documentId,
        hostname(requestHeaders.host)
      );
    } catch (err) {
      if (err instanceof BackendError && err.status < 500) {
        throw new Error(err.message);
      }
      throw err;
    }

    // Other spellings of the id would load a second copy of the document that
    // access changes, which match on the canonical name, cannot reach.
    if (
      documentName !== buildDocumentName(auth.documentId, auth.stateGeneration)
    ) {
      // A client of another state generation must connect to the current one.
      if (parts.documentId === auth.documentId) {
        const clientVersion = semver.valid(
          requestParameters.get("editorVersion")
        );
        throw clientVersion && semver.gte(clientVersion, minimumResetVersion)
          ? DocumentReset
          : EditorUpdateError;
      }
      throw new Error("Invalid document name");
    }

    // Changes from a read only connection are not accepted or synced to other
    // clients.
    if (auth.readOnly) {
      connection.readOnly = true;
    }

    return {
      user: auth.user,
      collectionId: auth.collectionId,
      expiresAt: auth.expiresAt ? new Date(auth.expiresAt) : undefined,
    };
  }

  async onConfigure({ instance }: onConfigurePayload) {
    this.instance = instance;
    this.expiryInterval ??= setInterval(() => {
      try {
        this.disconnectExpired();
      } catch (error) {
        Logger.error("Failed to close expired connections", toError(error));
      }
    }, Minute.ms).unref();
  }

  async onDestroy(_data: onDestroyPayload) {
    clearInterval(this.expiryInterval);
    this.expiryInterval = undefined;
    this.instance = undefined;
  }

  /**
   * Close every connection within the scope of an access change. A client
   * that kept its access reconnects with only a brief interruption, one that
   * has not is refused by `onAuthenticate`.
   *
   * @param scope The connections that may be affected by the change.
   * @returns The number of connections closed.
   * @throws {Error} If the scope is empty, which would match every connection.
   */
  disconnect(scope: AuthorizationScope): number {
    if (!Object.values(scope).some((value) => value !== undefined)) {
      throw new Error("An authorization scope must not be empty");
    }
    if (!this.instance) {
      return 0;
    }

    const affected: Connection[] = [];
    for (const [documentName, document] of this.instance.documents) {
      const documentId = parseDocumentName(documentName)?.documentId;
      if (
        !documentId ||
        (scope.documentIds && !scope.documentIds.includes(documentId))
      ) {
        continue;
      }

      for (const connection of document.getConnections()) {
        const context: SidecarContext = connection.context;
        const userId = context.user?.id;
        if (
          !userId ||
          (scope.userIds && !scope.userIds.includes(userId)) ||
          (scope.collectionId && context.collectionId !== scope.collectionId)
        ) {
          continue;
        }
        affected.push(connection);
      }
    }

    if (affected.length) {
      Logger.info(
        "multiplayer",
        `Closing ${affected.length} connections to authorize them again`,
        scope
      );
      for (const connection of affected) {
        connection.close(AuthorizationChanged);
      }
    }
    return affected.length;
  }

  /**
   * Close every connection that authenticated with a token which has since
   * expired. The client reconnects and must present a token that is valid.
   */
  disconnectExpired() {
    if (!this.instance) {
      return;
    }

    const now = new Date();
    const expired: Connection[] = [];
    for (const document of this.instance.documents.values()) {
      for (const connection of document.getConnections()) {
        const context: SidecarContext = connection.context;
        if (context.expiresAt && context.expiresAt <= now) {
          expired.push(connection);
        }
      }
    }

    if (expired.length) {
      Logger.info(
        "multiplayer",
        `Closing ${expired.length} connections with an expired token`
      );
      for (const connection of expired) {
        connection.close(AuthorizationChanged);
      }
    }
  }

  private instance?: Hocuspocus;

  private expiryInterval?: NodeJS.Timeout;
}

/**
 * Returns the hostname of a Host header, without its port.
 *
 * @param host The Host header.
 * @returns The hostname, or an empty string.
 */
function hostname(host: string | undefined): string {
  if (!host) {
    return "";
  }
  try {
    return new URL(`http://${host}`).hostname;
  } catch {
    return "";
  }
}
