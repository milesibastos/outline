import type { BackendUser } from "./Backend";

/** What a collaboration connection carries once authenticated. */
export interface SidecarContext {
  /** The user the connection belongs to. */
  user?: BackendUser;
  /** The collection the document was in when the connection was authorized. */
  collectionId?: string;
  /** When the connection's token expires. */
  expiresAt?: Date;
}
