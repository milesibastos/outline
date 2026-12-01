import { Node } from "prosemirror-model";
import { yDocToProsemirrorJSON } from "y-prosemirror";
import * as Y from "yjs";
import { ChangesetHelper } from "@shared/editor/lib/ChangesetHelper";
import textBetween from "@shared/editor/lib/textBetween";
import type { HeadingPrefixStyle, ProsemirrorData } from "@shared/types";
import { TextEditMode } from "@shared/types";
import { parser, schema, serializer } from "@server/editor";
import { MarkdownEditHelper } from "@server/models/helpers/MarkdownEditHelper";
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
export interface HTMLOptions {
  /** A title to include. */
  title?: string;
  /** Whether to include style tags (default: true). */
  includeStyles?: boolean;
  /** Whether to include the Mermaid renderer (default: false). */
  includeMermaid?: boolean;
  /** Whether to include the doctype and head (default: true). */
  includeHead?: boolean;
  /** Whether to center the content (default: true). */
  centered?: boolean;
  /** The base URL for relative links. */
  baseUrl?: string;
  /** The style of prefix displayed before headings. */
  headingPrefix?: HeadingPrefixStyle;
}

/**
 * Returns a Y.Doc holding the given base64 encoded state.
 *
 * @param state The collaborative state, base64 encoded.
 * @returns A new Y.Doc, which the caller must destroy.
 */
export function stateToYDoc(state: string): Y.Doc {
  const ydoc = new Y.Doc();
  Y.applyUpdate(ydoc, Buffer.from(state, "base64"));
  return ydoc;
}

/**
 * Returns the state of a Y.Doc, base64 encoded.
 *
 * @param ydoc The Y.Doc to encode.
 * @returns The state, base64 encoded.
 */
export function encodeState(ydoc: Y.Doc): string {
  return Buffer.from(Y.encodeStateAsUpdate(ydoc)).toString("base64");
}

/**
 * Returns the content of a collaborative document. It is round-tripped
 * through the schema so the JSON is canonical: the raw y-prosemirror output
 * has empty `attrs: {}` on marks, properties in another order and
 * undefined-valued attrs, which would otherwise look like edits.
 *
 * @param ydoc The collaborative document.
 * @returns The content as ProseMirror JSON.
 */
export function yDocToContent(ydoc: Y.Doc): ProsemirrorData {
  return JSON.parse(
    JSON.stringify(
      Node.fromJSON(schema, yDocToProsemirrorJSON(ydoc, "default")).toJSON()
    )
  ) as ProsemirrorData;
}

/**
 * Returns the content of base64 encoded collaborative state.
 *
 * @param state The collaborative state, base64 encoded.
 * @returns The content as ProseMirror JSON.
 */
export function stateToProsemirror(state: string): ProsemirrorData {
  const ydoc = stateToYDoc(state);
  try {
    return yDocToContent(ydoc);
  } finally {
    ydoc.destroy();
  }
}

/**
 * Returns a document as a ProseMirror node, from its content if it has any,
 * then its collaborative state, then its Markdown text, like
 * DocumentHelper.toProsemirror.
 *
 * @param source The stored document.
 * @returns The document as a ProseMirror node.
 */
export function toNode(source: DocumentSource): Node {
  if (source.content) {
    return Node.fromJSON(schema, source.content);
  }
  if (source.state) {
    const ydoc = stateToYDoc(source.state);
    try {
      return Node.fromJSON(schema, yDocToProsemirrorJSON(ydoc, "default"));
    } finally {
      ydoc.destroy();
    }
  }
  return parser.parse(source.text ?? "") ?? Node.fromJSON(schema, {});
}

/**
 * Parses Markdown into ProseMirror content.
 *
 * @param markdown The Markdown to parse.
 * @returns The content as ProseMirror JSON.
 */
export function markdownToProsemirror(markdown: string): ProsemirrorData {
  return toNode({ text: markdown }).toJSON() as ProsemirrorData;
}

/**
 * Serializes content as Markdown, like DocumentHelper.toMarkdown. This is
 * lossy and meant for export.
 *
 * @param content The ProseMirror content.
 * @param options.title A title to prepend as a level 1 heading.
 * @param options.commonMark Whether to write portable CommonMark.
 * @returns The Markdown.
 */
export function prosemirrorToMarkdown(
  content: ProsemirrorData,
  options: { title?: string; commonMark?: boolean } = {}
): string {
  const text = serializer
    .serialize(toNode({ content }), { commonMark: options.commonMark })
    .replace(/(^|\n)\\(\n|$)/g, "\n\n")
    .trim();
  return options.title !== undefined ? `# ${options.title}\n\n${text}` : text;
}

/**
 * Returns the text of content without formatting, as used for search.
 *
 * @param content The ProseMirror content.
 * @returns The plain text.
 */
export function prosemirrorToPlainText(content: ProsemirrorData): string {
  const node = toNode({ content });
  return textBetween(node, 0, node.content.size);
}

/**
 * Renders content as HTML. This is lossy and meant for export.
 *
 * @param content The ProseMirror content.
 * @param options Options for the HTML output.
 * @returns The HTML.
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
 * @param content The ProseMirror content.
 * @returns The state, base64 encoded.
 */
export function prosemirrorToState(content: ProsemirrorData): string {
  return ProsemirrorHelper.flatten(content).toString("base64");
}

/**
 * Renders the newer content as HTML with the changes from the older content
 * highlighted, like DocumentHelper.diff.
 *
 * @param before The older content, or null when there is none.
 * @param after The newer content.
 * @param options Options for the HTML output.
 * @returns The HTML.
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
 * @param update The document and the edit.
 * @returns The new content and Markdown text, and state if the document had state.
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
