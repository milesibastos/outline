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
import { getHostname } from "@shared/utils/urls";
import { Minute } from "@shared/utils/time";
import { AuthenticationError, AuthorizationError } from "@server/errors";
import Logger from "@server/logging/Logger";
import type { Backend } from "../Backend";
import { BackendError } from "../Backend";
import type { SidecarContext } from "../types";

/** The first editor version that can handle the DocumentReset close event. */
const minimumResetVersion = "17.1.0";

/**
 * Describes which connections are affected by an access change. A connection
 * is closed only when it matches every property provided, so an empty scope
 * matches all of them. Unlike the Node server's, it has no groupId: the Go
 * server passes the group's members as userIds.
 */
export interface AuthorizationScope {
  /** Restrict to connections belonging to one of these users. */
  userIds?: string[];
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
      throw AuthenticationError("Invalid document name");
    }
    if (!token) {
      throw AuthenticationError("Authentication required");
    }

    let auth;
    try {
      auth = await this.backend.authenticate(
        token,
        parts.documentId,
        getHostname(`http://${requestHeaders.host}`) ?? ""
      );
    } catch (err) {
      if (err instanceof BackendError && err.status < 500) {
        throw err.status === 403
          ? AuthorizationError(err.message)
          : AuthenticationError(err.message);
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
      throw AuthenticationError("Invalid document name");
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
   * @param scope the connections that may be affected by the change.
   */
  disconnect(scope: AuthorizationScope) {
    this.closeWhere(
      (documentId, context) =>
        (!scope.documentIds || scope.documentIds.includes(documentId)) &&
        (!scope.userIds ||
          (!!context.user && scope.userIds.includes(context.user.id))) &&
        (!scope.collectionId || context.collectionId === scope.collectionId),
      "to authorize them again"
    );
  }

  /**
   * Close every connection that authenticated with a token which has since
   * expired. The client reconnects and must present a token that is valid.
   */
  disconnectExpired() {
    const now = new Date();
    this.closeWhere(
      (_documentId, context) => !!context.expiresAt && context.expiresAt <= now,
      "with an expired token"
    );
  }

  /**
   * Close the authenticated connections that match a condition, with
   * AuthorizationChanged so that their clients reconnect.
   *
   * @param matches whether a connection to a document must close.
   * @param reason why they close, for the log.
   */
  private closeWhere(
    matches: (documentId: string, context: SidecarContext) => boolean,
    reason: string
  ) {
    const affected: Connection[] = [];
    for (const [documentName, document] of this.instance?.documents ?? []) {
      const documentId = parseDocumentName(documentName)?.documentId;
      if (!documentId) {
        continue;
      }
      for (const connection of document.getConnections()) {
        const context: SidecarContext = connection.context;
        if (context.user && matches(documentId, context)) {
          affected.push(connection);
        }
      }
    }

    if (affected.length) {
      Logger.info(
        "multiplayer",
        `Closing ${affected.length} connections ${reason}`
      );
      for (const connection of affected) {
        connection.close(AuthorizationChanged);
      }
    }
  }

  private instance?: Hocuspocus;

  private expiryInterval?: NodeJS.Timeout;
}
