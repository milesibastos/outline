import type {
  Connection,
  Extension,
  Hocuspocus,
  onAuthenticatePayload,
  onConfigurePayload,
  onDestroyPayload,
} from "@hocuspocus/server";
import { uniq } from "es-toolkit";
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
 * matches all of them.
 */
export interface AuthorizationScope {
  /** Restrict to connections belonging to one of these users. */
  userIds?: string[];
  /** Restrict to connections belonging to members of this group. */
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
   * has not is refused by `onAuthenticate`. The Go server resolves the
   * members of the group and the documents in the collection.
   *
   * @param scope the connections that may be affected by the change.
   * @returns a promise that resolves once the connections have been closed.
   */
  async disconnect(scope: AuthorizationScope) {
    let affected = this.connections(
      (documentId, context) =>
        (!scope.documentIds || scope.documentIds.includes(documentId)) &&
        (!scope.userIds ||
          (!!context.user && scope.userIds.includes(context.user.id)))
    );

    if ((scope.groupId || scope.collectionId) && affected.length) {
      const narrowed = await this.backend.scope({
        groupId: scope.groupId,
        userIds: uniq(affected.map((item) => item.userId)),
        collectionId: scope.collectionId,
        documentIds: uniq(affected.map((item) => item.documentId)),
      });
      const userIds = new Set(narrowed.userIds);
      const documentIds = new Set(narrowed.documentIds);
      affected = affected.filter(
        (item) => userIds.has(item.userId) && documentIds.has(item.documentId)
      );
    }

    this.close(affected, "to authorize them again");
  }

  /**
   * Close every connection that authenticated with a token which has since
   * expired. The client reconnects and must present a token that is valid.
   */
  disconnectExpired() {
    const now = new Date();
    this.close(
      this.connections(
        (_documentId, context) =>
          !!context.expiresAt && context.expiresAt <= now
      ),
      "with an expired token"
    );
  }

  /**
   * The authenticated connections that match a condition.
   *
   * @param matches whether a connection to a document matches.
   * @returns the connections, with their document and user.
   */
  private connections(
    matches: (documentId: string, context: SidecarContext) => boolean
  ) {
    const found: {
      documentId: string;
      userId: string;
      connection: Connection;
    }[] = [];
    for (const [documentName, document] of this.instance?.documents ?? []) {
      const documentId = parseDocumentName(documentName)?.documentId;
      if (!documentId) {
        continue;
      }
      for (const connection of document.getConnections()) {
        const context: SidecarContext = connection.context;
        if (context.user && matches(documentId, context)) {
          found.push({ documentId, userId: context.user.id, connection });
        }
      }
    }
    return found;
  }

  /**
   * Close connections with AuthorizationChanged, so that their clients
   * reconnect.
   *
   * @param affected the connections to close.
   * @param reason why they close, for the log.
   */
  private close(affected: { connection: Connection }[], reason: string) {
    if (!affected.length) {
      return;
    }
    Logger.info(
      "multiplayer",
      `Closing ${affected.length} connections ${reason}`
    );
    for (const { connection } of affected) {
      connection.close(AuthorizationChanged);
    }
  }

  private instance?: Hocuspocus;

  private expiryInterval?: NodeJS.Timeout;
}
