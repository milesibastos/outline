import type { IncomingMessage, ServerResponse } from "node:http";
import type { ProsemirrorData } from "@shared/types";
import { MentionType, TextEditMode } from "@shared/types";
import { toError } from "@shared/utils/error";
import {
  AuthenticationError,
  NotFoundError,
  PayloadTooLargeError,
  ValidationError,
} from "@server/errors";
import Logger from "@server/logging/Logger";
import { safeEqual } from "@server/utils/crypto";
import { anchorComment, commentMarks, prepareComment } from "./comments";
import type {
  DocumentSource,
  HTMLOptions,
  MarkdownUpdate,
  TemplateApplication,
} from "./content";
import type { EmailSnippetKind } from "./emails";
import { emailSnippet, emailSnippetKinds } from "./emails";
import {
  applyMarkdownUpdate,
  applyTemplate,
  convertDocument,
  documentTransforms,
  convertImport,
  markdownToProsemirror,
  prosemirrorDiff,
  prosemirrorToHTML,
  prosemirrorToStaticHTML,
  prosemirrorToMarkdown,
  prosemirrorToPlainText,
  prosemirrorToState,
  restoreRevision,
  serializeImport,
  serializeProsemirror,
  stateToProsemirror,
} from "./content";
import type { NotionPage } from "plugins/notion/server/utils/NotionConverter";
import { NotionConverter } from "plugins/notion/server/utils/NotionConverter";
import type {
  AuthenticationExtension,
  AuthorizationScope,
} from "./extensions/AuthenticationExtension";
import type { APIUpdateExtension } from "./extensions/APIUpdateExtension";

/**
 * The HTTP API the Go server calls: ProseMirror conversions, and the
 * notifications that replace the Node server's Redis channels. Every route is
 * POST /<route> with a JSON body and the shared secret as a bearer token, and
 * answers 200 with a JSON object, or {error, message} with an error status.
 *
 * - documents.applyUpdate is DocumentHelper.applyMarkdownToDocument: editMode
 *   is replace (the default, also for an empty string), append, prepend or
 *   patch (with findText). The returned state carries the edit as one Y.js
 *   change, so after saving it the Go server calls collaboration.reload and
 *   open editors receive it.
 * - collaboration.disconnect replaces AuthenticationExtension.invalidate. A
 *   connection closes when it matches every one of userIds, collectionId and
 *   documentIds given, and its client reconnects at once if it kept access.
 *   Group membership is not known here, so for a group change the Go server
 *   passes the group's members as userIds, and groupId is refused.
 *   collectionId matches the collection the document was in when the
 *   connection was authorized.
 * - documents.restoreRevision is Document.restoreFromRevision: the revision
 *   (content, or text for old revisions) applied to the document's state as
 *   one change, which the Go server saves and then calls
 *   collaboration.reload for.
 * - documents.applyTemplate fills in a template's variables for a new
 *   document, as documentCreator does, formatting dates in the user's
 *   language.
 * - documents.convertImport and documents.serializeImport are the two halves
 *   of documentImporter, around the Go server copying external images to
 *   attachments. The file travels base64 encoded as data.
 * - documents.convert is DocumentConverter.convert, which the Markdown
 *   importer runs on each page; extractTitle defaults to true. transform
 *   names an importer's transformDocument, such as slab.
 * - comments.prepare, comments.anchor and documents.commentMarks serve the
 *   comments.* endpoints, see ./comments.
 * - emails.snippet renders the document content of a notification email,
 *   with its CSS inlined, see ./emails. html is null when there is nothing
 *   to show.
 * - notion.toProsemirror is NotionConverter.page, for the Notion import:
 *   blocks are a page's blocks as Notion's API returns them, each with the
 *   blocks it holds under children.
 */
export class Api {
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
      "prosemirror.serialize": (body) => ({
        markdown: serializeProsemirror(content(body, "content")),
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
      "prosemirror.toStaticHTML": async (body) => ({
        html: await prosemirrorToStaticHTML(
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
      "emails.snippet": async (body) => ({
        html:
          (await emailSnippet({
            kind: snippetKind(body),
            content: content(body, "content"),
            before: body.before ? content(body, "before") : undefined,
            mention: mentionFilter(body),
            options: htmlOptions(body),
          })) ?? null,
      }),
      "documents.applyUpdate": (body) => applyMarkdownUpdate(update(body)),
      "documents.restoreRevision": (body) =>
        restoreRevision({
          state: optionalString(body, "state"),
          revision: source(object(body, "revision")),
        }),
      "documents.applyTemplate": (body) =>
        applyTemplate({
          template: source(object(body, "template")),
          title: string(body, "title"),
          user: templateUser(object(body, "user")),
        }),
      "documents.convertImport": (body) =>
        convertImport(
          Buffer.from(string(body, "data"), "base64"),
          string(body, "fileName"),
          string(body, "mimeType")
        ),
      "documents.convert": (body) =>
        convertDocument(
          Buffer.from(string(body, "data"), "base64"),
          string(body, "fileName"),
          string(body, "mimeType"),
          {
            extractTitle: body.extractTitle !== false,
            transform: transform(body),
          }
        ),
      "documents.serializeImport": (body) =>
        serializeImport(content(body, "content"), string(body, "title")),
      "notion.toProsemirror": (body) => ({
        content: NotionConverter.page({ children: blocks(body) } as NotionPage),
      }),
      "documents.commentMarks": (body) => ({
        marks: commentMarks(source(body)),
      }),
      "comments.prepare": (body) =>
        prepareComment({
          data: body.data as ProsemirrorData | null | undefined,
          text: optionalString(body, "text"),
        }),
      "comments.anchor": (body) =>
        anchorComment({
          ...source(body),
          commentId: string(body, "commentId"),
          userId: string(body, "userId"),
          anchorText: optionalString(body, "anchorText"),
          anchorPrefix: optionalString(body, "anchorPrefix"),
          anchorSuffix: optionalString(body, "anchorSuffix"),
          anchorNodeId: optionalString(body, "anchorNodeId"),
        }),
      "collaboration.reload": async (body) => {
        await apiUpdates.reload(string(body, "documentId"));
        return { ok: true };
      },
      "collaboration.disconnect": (body) => {
        // Group membership is not known here, a group's members are sent as
        // userIds. Ignoring a group would widen or empty the scope.
        if (body.groupId !== undefined && body.groupId !== null) {
          throw ValidationError("groupId is not supported, send userIds");
        }

        const scope: AuthorizationScope = {
          userIds: optionalStrings(body, "userIds"),
          collectionId: optionalString(body, "collectionId"),
          documentIds: optionalStrings(body, "documentIds"),
        };
        if (!Object.values(scope).some((value) => value !== undefined)) {
          throw ValidationError("The scope must not be empty");
        }
        authentication.disconnect(scope);
        return { ok: true };
      },
    };
  }

  /**
   * Handles an HTTP request.
   *
   * @param req the request.
   * @param res the response.
   */
  handle = async (req: IncomingMessage, res: ServerResponse) => {
    const path = new URL(req.url ?? "/", "http://localhost").pathname;
    try {
      if (req.method === "GET" && path === "/_health") {
        return send(res, 200, { ok: true });
      }
      const route = this.routes[path.slice(1)];
      if (req.method !== "POST" || !route) {
        throw NotFoundError("Not found");
      }
      if (!this.isAuthorized(req)) {
        throw AuthenticationError("Invalid sidecar secret");
      }
      send(res, 200, await route(await readBody(req)));
    } catch (err) {
      const error = toError(err) as Error & { status?: number; id?: string };
      const status = error.status;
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

  private routes: Record<string, Route>;

  private isAuthorized(req: IncomingMessage) {
    return safeEqual(req.headers.authorization, `Bearer ${this.secret}`);
  }
}

/** The largest request body accepted, in bytes. */
const maxBodyLength = 50 * 1024 * 1024;

type Body = Record<string, unknown>;
type Route = (body: Body) => unknown;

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
      throw PayloadTooLargeError("Body is too large");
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
  throw ValidationError("The body must be a JSON object");
}

function string(body: Body, key: string): string {
  const value = body[key];
  if (typeof value !== "string") {
    throw ValidationError(`${key} must be a string`);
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
    throw ValidationError(`${key} must be an array of strings`);
  }
  return value;
}

function content(body: Body, key: string): ProsemirrorData {
  const value = body[key] as ProsemirrorData | undefined;
  if (!value || typeof value !== "object" || value.type !== "doc") {
    throw ValidationError(`${key} must be a ProseMirror document`);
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

function snippetKind(body: Body): EmailSnippetKind {
  const kind = string(body, "kind");
  const match = emailSnippetKinds.find((item) => item === kind);
  if (!match) {
    throw ValidationError(
      `kind must be one of ${emailSnippetKinds.join(", ")}`
    );
  }
  return match;
}

/** The type and modelId of the mentions to look for, for emails.snippet. */
function mentionFilter(body: Body) {
  const value = body.mention;
  if (value === undefined || value === null) {
    return undefined;
  }
  if (!isBody(value)) {
    throw ValidationError("mention must be an object");
  }
  const type = optionalString(value, "type");
  const mentionType = Object.values(MentionType).find((item) => item === type);
  if (type !== undefined && !mentionType) {
    throw ValidationError(
      `mention.type must be one of ${Object.values(MentionType).join(", ")}`
    );
  }
  return {
    type: mentionType,
    modelId: optionalString(value, "modelId"),
  };
}

function blocks(body: Body): NotionPage["children"] {
  if (!Array.isArray(body.blocks) || !body.blocks.every(isBody)) {
    throw ValidationError("blocks must be an array of objects");
  }
  return body.blocks as NotionPage["children"];
}

function isBody(value: unknown): value is Body {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

function object(body: Body, key: string): Body {
  const value = body[key];
  if (!isBody(value)) {
    throw ValidationError(`${key} must be an object`);
  }
  return value;
}

/** Reads the user a template is applied for. */
function templateUser(body: Body): TemplateApplication["user"] {
  return {
    name: string(body, "name"),
    language: optionalString(body, "language") ?? null,
  };
}

/** Reads a document's state, content and text. */
function source(body: Body): DocumentSource {
  return {
    state: optionalString(body, "state"),
    content: body.content ? content(body, "content") : undefined,
    text: optionalString(body, "text"),
  };
}

function transform(body: Body): string | undefined {
  // An empty string, the Go client's zero value, is no transform.
  const value = optionalString(body, "transform") || undefined;
  if (value !== undefined && !Object.hasOwn(documentTransforms, value)) {
    throw ValidationError(
      `transform must be one of ${Object.keys(documentTransforms).join(", ")}`
    );
  }
  return value;
}

function update(body: Body): MarkdownUpdate {
  // The Go client sends its zero value, an empty string, for the default.
  const editMode = optionalString(body, "editMode") || TextEditMode.Replace;
  if (!Object.values<string>(TextEditMode).includes(editMode)) {
    throw ValidationError(
      `editMode must be one of ${Object.values(TextEditMode).join(", ")}`
    );
  }
  return {
    ...source(body),
    markdown: string(body, "markdown"),
    editMode: editMode as TextEditMode,
    findText: optionalString(body, "findText"),
    actorId: optionalString(body, "actorId"),
  };
}
