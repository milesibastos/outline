import type { BackendUser } from "./Backend";

/** What a collaboration connection carries once authenticated. */
export interface SidecarContext {
  /** The user the connection belongs to. */
  user?: BackendUser;
  /** When the connection's token expires. */
  expiresAt?: Date;
}
