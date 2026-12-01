import { timingSafeEqual } from "node:crypto";
import type { IncomingMessage, ServerResponse } from "node:http";
import type { ProsemirrorData } from "@shared/types";
import { TextEditMode } from "@shared/types";
import { toError } from "@shared/utils/error";
import Logger from "@server/logging/Logger";
import type { HTMLOptions, MarkdownUpdate } from "./content";
import {
  applyMarkdownUpdate,
  markdownToProsemirror,
  prosemirrorDiff,
  prosemirrorToHTML,
  prosemirrorToMarkdown,
  prosemirrorToPlainText,
  prosemirrorToState,
  stateToProsemirror,
} from "./content";
import type {
  AuthenticationExtension,
  AuthorizationScope,
} from "./extensions/AuthenticationExtension";
import type { APIUpdateExtension } from "./extensions/APIUpdateExtension";

/** The largest request body accepted, in bytes. */
const maxBodyLength = 50 * 1024 * 1024;

/** A request the client got wrong. */
class RequestError extends Error {
  constructor(
    public status: number,
    public id: string,
    message: string
  ) {
    super(message);
  }
}

type Body = Record<string, unknown>;
type Route = (body: Body) => unknown;

/**
 * The HTTP API the Go server calls: ProseMirror conversions, and the
 * notifications that replace the Node server's Redis channels. Every route is
 * POST /<route> with a JSON body and the shared secret as a bearer token, and
 * answers 200 with a JSON object, or {error, message} with an error status.
 */
export class Api {
  private routes: Record<string, Route>;

  constructor(
    private secret: string,
    authentication: AuthenticationExtension,
    apiUpdates: APIUpdateExtension
  ) {
    this.routes = {
      "markdown.toProsemirror": (body) => ({
        content: markdownToProsemirror(string(body, "markdown")),
      }),
      "prosemirror.toMarkdown": (body) => ({
        markdown: prosemirrorToMarkdown(content(body, "content"), {
          title: optionalString(body, "title"),
          commonMark: body.commonMark === true,
        }),
      }),
      "prosemirror.toPlainText": (body) => ({
        text: prosemirrorToPlainText(content(body, "content")),
      }),
      "prosemirror.toHTML": async (body) => ({
        html: await prosemirrorToHTML(
          content(body, "content"),
          htmlOptions(body)
        ),
      }),
      "prosemirror.toState": (body) => ({
        state: prosemirrorToState(content(body, "content")),
      }),
      "state.toProsemirror": (body) => ({
        content: stateToProsemirror(string(body, "state")),
      }),
      "prosemirror.diff": async (body) => ({
        html: await prosemirrorDiff(
          body.before ? content(body, "before") : null,
          content(body, "after"),
          htmlOptions(body)
        ),
      }),
      "documents.applyUpdate": (body) => applyMarkdownUpdate(update(body)),
      "collaboration.reload": async (body) => {
        await apiUpdates.reload(string(body, "documentId"));
        return { ok: true };
      },
      "collaboration.disconnect": (body) => {
        const scope: AuthorizationScope = {
          userIds: optionalStrings(body, "userIds"),
          groupId: optionalString(body, "groupId"),
          collectionId: optionalString(body, "collectionId"),
          documentIds: optionalStrings(body, "documentIds"),
        };
        if (!Object.values(scope).some((value) => value !== undefined)) {
          throw validation("The scope must not be empty");
        }
        authentication.disconnect(scope);
        return { ok: true };
      },
    };
  }

  /**
   * Handles an HTTP request.
   *
   * @param req The request.
   * @param res The response.
   */
  handle = async (req: IncomingMessage, res: ServerResponse) => {
    const path = new URL(req.url ?? "/", "http://localhost").pathname;
    try {
      if (req.method === "GET" && path === "/_health") {
        return send(res, 200, { ok: true });
      }
      const route = this.routes[path.slice(1)];
      if (req.method !== "POST" || !route) {
        throw new RequestError(404, "not_found", "Not found");
      }
      if (!this.isAuthorized(req)) {
        throw new RequestError(
          401,
          "authentication_required",
          "Invalid sidecar secret"
        );
      }
      send(res, 200, await route(await readBody(req)));
    } catch (err) {
      const error = toError(err) as Error & { status?: number; id?: string };
      const status = err instanceof RequestError ? err.status : error.status;
      if (status && status < 500) {
        return send(res, status, {
          error: error.id ?? "validation_error",
          message: error.message,
        });
      }
      Logger.error("Sidecar request failed", error, { path });
      send(res, 500, { error: "internal_error", message: "Internal error" });
    }
  };

  private isAuthorized(req: IncomingMessage) {
    const given = Buffer.from(req.headers.authorization ?? "");
    const expected = Buffer.from(`Bearer ${this.secret}`);
    return given.length === expected.length && timingSafeEqual(given, expected);
  }
}

function send(res: ServerResponse, status: number, body: unknown) {
  const json = JSON.stringify(body);
  res.writeHead(status, {
    "Content-Type": "application/json",
    "Content-Length": Buffer.byteLength(json),
  });
  res.end(json);
}

async function readBody(req: IncomingMessage): Promise<Body> {
  const chunks: Buffer[] = [];
  let length = 0;
  for await (const chunk of req) {
    length += chunk.length;
    if (length > maxBodyLength) {
      throw new RequestError(413, "payload_too_large", "Body is too large");
    }
    chunks.push(chunk);
  }
  try {
    const body = JSON.parse(Buffer.concat(chunks).toString("utf8") || "{}");
    if (body && typeof body === "object" && !Array.isArray(body)) {
      return body;
    }
  } catch {
    // Answered below.
  }
  throw validation("The body must be a JSON object");
}

function validation(message: string) {
  return new RequestError(400, "validation_error", message);
}

function string(body: Body, key: string): string {
  const value = body[key];
  if (typeof value !== "string") {
    throw validation(`${key} must be a string`);
  }
  return value;
}

function optionalString(body: Body, key: string): string | undefined {
  return body[key] === undefined || body[key] === null
    ? undefined
    : string(body, key);
}

function optionalStrings(body: Body, key: string): string[] | undefined {
  const value = body[key];
  if (value === undefined || value === null) {
    return undefined;
  }
  if (!Array.isArray(value) || value.some((item) => typeof item !== "string")) {
    throw validation(`${key} must be an array of strings`);
  }
  return value;
}

function content(body: Body, key: string): ProsemirrorData {
  const value = body[key] as ProsemirrorData | undefined;
  if (!value || typeof value !== "object" || value.type !== "doc") {
    throw validation(`${key} must be a ProseMirror document`);
  }
  return value;
}

function htmlOptions(body: Body): HTMLOptions {
  const flag = (key: string) =>
    typeof body[key] === "boolean" ? (body[key] as boolean) : undefined;
  return {
    title: optionalString(body, "title"),
    includeStyles: flag("includeStyles"),
    includeMermaid: flag("includeMermaid"),
    includeHead: flag("includeHead"),
    centered: flag("centered"),
    baseUrl: optionalString(body, "baseUrl"),
    headingPrefix: optionalString(body, "headingPrefix") as
      | HTMLOptions["headingPrefix"]
      | undefined,
  };
}

function update(body: Body): MarkdownUpdate {
  const editMode = optionalString(body, "editMode") ?? TextEditMode.Replace;
  if (!Object.values<string>(TextEditMode).includes(editMode)) {
    throw validation(
      `editMode must be one of ${Object.values(TextEditMode).join(", ")}`
    );
  }
  return {
    state: optionalString(body, "state"),
    content: body.content ? content(body, "content") : undefined,
    text: optionalString(body, "text"),
    markdown: string(body, "markdown"),
    editMode: editMode as TextEditMode,
    findText: optionalString(body, "findText"),
    actorId: optionalString(body, "actorId"),
  };
}
