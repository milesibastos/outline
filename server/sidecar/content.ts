import mime from "mime-types";
import { Node } from "prosemirror-model";
import * as Y from "yjs";
import { truncate } from "es-toolkit/compat";
import { ChangesetHelper } from "@shared/editor/lib/ChangesetHelper";
import textBetween from "@shared/editor/lib/textBetween";
import type { ProsemirrorData } from "@shared/types";
import { TextEditMode } from "@shared/types";
import { DocumentValidation } from "@shared/validations";
import { DocumentConverter } from "@server/converters/DocumentConverter";
import { parser, schema, serializer } from "@server/editor";
import { InvalidRequestError } from "@server/errors";
import { MarkdownEditHelper } from "@server/models/helpers/MarkdownEditHelper";
import type { HTMLOptions as ProsemirrorHTMLOptions } from "@server/models/helpers/ProsemirrorHelper";
import { ProsemirrorHelper } from "@server/models/helpers/ProsemirrorHelper";

/**
 * Conversions of document content for the Go server, the model-free
 * counterparts of DocumentHelper. Collaborative state travels as base64.
 */

/** A document's stored content, in any of the forms it can have. */
export interface DocumentSource {
  /** The collaborative state, base64 encoded. */
  state?: string | null;
  /** The ProseMirror content. */
  content?: ProsemirrorData | null;
  /** The deprecated Markdown text, for documents without content. */
  text?: string | null;
}

/** Options for HTML output. */
export type HTMLOptions = Omit<ProsemirrorHTMLOptions, "changes" | "cspNonce">;

/**
 * Runs fn with a Y.Doc holding the given base64 encoded state, then destroys
 * the Y.Doc.
 *
 * @param state the collaborative state, base64 encoded.
 * @param fn what to do with the Y.Doc.
 * @returns what fn returns.
 */
function withState<T>(state: string, fn: (ydoc: Y.Doc) => T): T {
  const ydoc = new Y.Doc();
  try {
    Y.applyUpdate(ydoc, Buffer.from(state, "base64"));
    return fn(ydoc);
  } finally {
    ydoc.destroy();
  }
}

/**
 * Returns a document as a ProseMirror node, from its content if it has any,
 * then its collaborative state, then its Markdown text, like
 * DocumentHelper.toProsemirror.
 *
 * @param source the stored document.
 * @returns the document as a ProseMirror node.
 */
export function toNode(source: DocumentSource): Node {
  if (source.content) {
    return Node.fromJSON(schema, source.content);
  }
  if (source.state) {
    return withState(source.state, (ydoc) => ProsemirrorHelper.fromYDoc(ydoc));
  }
  return parser.parse(source.text ?? "") ?? Node.fromJSON(schema, {});
}

/**
 * Returns the content of base64 encoded collaborative state.
 *
 * @param state the collaborative state, base64 encoded.
 * @returns the content as ProseMirror JSON.
 */
export function stateToProsemirror(state: string): ProsemirrorData {
  return ProsemirrorHelper.toCanonicalJSON(toNode({ state }));
}

/**
 * Parses Markdown into ProseMirror content.
 *
 * @param markdown the Markdown to parse.
 * @returns the content as ProseMirror JSON.
 */
export function markdownToProsemirror(markdown: string): ProsemirrorData {
  return toNode({ text: markdown }).toJSON() as ProsemirrorData;
}

/**
 * Serializes content as Markdown, like DocumentHelper.toMarkdown. This is
 * lossy and meant for export.
 *
 * @param content the ProseMirror content.
 * @param options.title a title to prepend as a level 1 heading, with any
 * emoji icon already in front of it.
 * @param options.commonMark whether to write portable CommonMark.
 * @returns the Markdown.
 */
export function prosemirrorToMarkdown(
  content: ProsemirrorData,
  options: { title?: string; commonMark?: boolean } = {}
): string {
  const text = ProsemirrorHelper.toMarkdown(toNode({ content }), options);
  return options.title !== undefined ? `# ${options.title}\n\n${text}` : text;
}

/**
 * Returns the text of content without formatting, as used for search.
 *
 * @param content the ProseMirror content.
 * @returns the plain text.
 */
export function prosemirrorToPlainText(content: ProsemirrorData): string {
  const node = toNode({ content });
  return textBetween(node, 0, node.content.size);
}

/**
 * Renders content as HTML. This is lossy and meant for export.
 *
 * @param content the ProseMirror content.
 * @param options options for the HTML output.
 * @returns the HTML.
 */
export function prosemirrorToHTML(
  content: ProsemirrorData,
  options: HTMLOptions = {}
): Promise<string> {
  return ProsemirrorHelper.toHTML(toNode({ content }), options);
}

/**
 * Builds the collaborative state of a document that has none yet.
 *
 * @param content the ProseMirror content.
 * @returns the state, base64 encoded.
 */
export function prosemirrorToState(content: ProsemirrorData): string {
  return ProsemirrorHelper.flatten(content).toString("base64");
}

/**
 * Renders the newer content as HTML with the changes from the older content
 * highlighted, like DocumentHelper.diff.
 *
 * @param before the older content, or null when there is none.
 * @param after the newer content.
 * @param options options for the HTML output.
 * @returns the HTML.
 */
export function prosemirrorDiff(
  before: ProsemirrorData | null,
  after: ProsemirrorData,
  options: HTMLOptions = {}
): Promise<string> {
  const changeset = before ? ChangesetHelper.getChangeset(after, before) : null;
  return ProsemirrorHelper.toHTML(toNode({ content: after }), {
    ...options,
    changes: changeset?.changes,
  });
}

/** An edit of a document's Markdown made through the API. */
export interface MarkdownUpdate extends DocumentSource {
  /** The Markdown to apply. */
  markdown: string;
  /** How to apply it (default: replace). */
  editMode?: TextEditMode;
  /** The Markdown to replace, in patch mode. */
  findText?: string;
  /** The user making the edit, who new mentions are attributed to. */
  actorId?: string;
}

/**
 * Applies Markdown to a document, like DocumentHelper.applyMarkdownToDocument.
 * Collaborative state is updated with a single change when the document has
 * state, so open editors receive the edit.
 *
 * @param update the document and the edit.
 * @returns the new content and Markdown text, and state if the document had state.
 */
export function applyMarkdownUpdate(update: MarkdownUpdate): {
  content: ProsemirrorData;
  text: string;
  state?: string;
} {
  const { doc, text } = MarkdownEditHelper.apply(
    () => toNode(update),
    update.markdown,
    update.editMode ?? TextEditMode.Replace,
    update.findText,
    update.actorId
  );
  const state = update.state
    ? Buffer.from(
        MarkdownEditHelper.applyToState(
          Buffer.from(update.state, "base64"),
          doc
        )
      ).toString("base64")
    : undefined;
  return { content: doc.toJSON() as ProsemirrorData, text, state };
}

/** A file converted for import, before its images are copied. */
export interface ConvertedImport {
  /** The converted content. */
  content: ProsemirrorData;
  /** The title: the one the file declares, or else its name. */
  title: string;
  /** The emoji the file leads with, if any. */
  icon?: string;
}

/**
 * Converts a file to a document, the first half of documentImporter: the
 * file's title, or its name without its extension, truncated, and its
 * content. Copying external images to attachments is left to the Go server,
 * which then calls serializeImport.
 *
 * @param data the file.
 * @param fileName the file's name, with its extension.
 * @param mimeType the file's mime type.
 * @returns the content, title and icon.
 */
export async function convertImport(
  data: Buffer,
  fileName: string,
  mimeType: string
): Promise<ConvertedImport> {
  // Find valid extensions and remove them from the title
  const extensions = [
    "docx",
    "md",
    "markdown",
    "htm",
    "html",
    "csv",
    "tsv",
    "mhtml",
    "mht",
    "eml",
    "textpack",
    "pdf",
    ...(mime.extensions[mimeType] ?? []),
  ];
  const fileTitle = fileName.replace(
    new RegExp(`\\.(${extensions.join("|")})$`, "i"),
    ""
  );

  const { doc, title, icon } = await DocumentConverter.convert(
    data,
    fileName,
    mimeType
  );
  return {
    content: doc.toJSON() as ProsemirrorData,
    title: truncate(title || fileTitle, {
      length: DocumentValidation.maxTitleLength,
    }),
    icon,
  };
}

/**
 * Serializes imported content, the second half of documentImporter: its
 * Markdown text, empty for a document of empty paragraphs, and its
 * collaborative state, which must fit DocumentValidation.maxStateLength.
 *
 * @param content the imported content, with its images copied.
 * @param title the document's title, for the error when it is too large.
 * @returns the text, and the state base64 encoded.
 */
export function serializeImport(
  content: ProsemirrorData,
  title: string
): { text: string; state: string } {
  const doc = toNode({ content });
  let text = serializer.serialize(doc).trim();
  // Empty paragraphs serialize to escaped newlines/backslashes, treat as empty
  if (/^[\\\s]*$/.test(text)) {
    text = "";
  }

  const state = ProsemirrorHelper.toState(ProsemirrorHelper.toYDoc(content));
  if (state.length > DocumentValidation.maxStateLength) {
    throw InvalidRequestError(
      `The document "${title}" is too large to import, please reduce the length and try again`
    );
  }
  return { text, state: Buffer.from(state).toString("base64") };
}
