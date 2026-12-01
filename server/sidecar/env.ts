/** The sidecar's settings, read from the environment. */
export interface SidecarEnv {
  /** The port the sidecar listens on (SIDECAR_PORT, default 3002). */
  port: number;
  /** The interface the sidecar listens on (SIDECAR_HOST, default 127.0.0.1). */
  host: string;
  /**
   * The secret that the sidecar and the Go server authenticate each other
   * with (SIDECAR_SECRET). Required.
   */
  secret: string;
  /** The URL of the Go server (POCKETBASE_URL, default http://127.0.0.1:8090). */
  serverUrl: string;
}

/**
 * Reads the sidecar's settings.
 *
 * @param environment the environment to read, process.env by default.
 * @returns the settings.
 * @throws {Error} if SIDECAR_SECRET is missing.
 */
export function readEnv(
  environment: NodeJS.ProcessEnv = process.env
): SidecarEnv {
  const secret = environment.SIDECAR_SECRET ?? "";
  if (!secret) {
    throw new Error(
      "SIDECAR_SECRET must be set, to the same value as on the Go server."
    );
  }
  return {
    port: Number(environment.SIDECAR_PORT || 3002),
    host: environment.SIDECAR_HOST || "127.0.0.1",
    secret,
    serverUrl: (environment.POCKETBASE_URL || "http://127.0.0.1:8090").replace(
      /\/+$/,
      ""
    ),
  };
}
