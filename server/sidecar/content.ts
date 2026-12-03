import { Node } from "prosemirror-model";
import * as Y from "yjs";
import { ChangesetHelper } from "@shared/editor/lib/ChangesetHelper";
import textBetween from "@shared/editor/lib/textBetween";
import { withTrailingNode } from "@shared/editor/lib/trailingNode";
import type { ProsemirrorData } from "@shared/types";
import { TextEditMode } from "@shared/types";
import { ProsemirrorHelper as SharedProsemirrorHelper } from "@shared/utils/ProsemirrorHelper";
import { TextHelper } from "@shared/utils/TextHelper";
import { iso6393To1 } from "@shared/utils/language";
import {
  convertForImport,
  serializeForImport,
} from "@server/commands/documentImporter";
import { DocumentConverter } from "@server/converters/DocumentConverter";
import { parser, schema, serializer } from "@server/editor";
import { MarkdownEditHelper } from "@server/models/helpers/MarkdownEditHelper";
import type { HTMLOptions as ProsemirrorHTMLOptions } from "@server/models/helpers/ProsemirrorHelper";
import { ProsemirrorHelper } from "@server/models/helpers/ProsemirrorHelper";
import { convertSlabFileLinks } from "./slab";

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
 * Serializes content as Markdown without normalizing the serializer's
 * output, which patch edits match against, as DocumentHelper.toMarkdownDiff
 * does.
 *
 * @param content the ProseMirror content.
 * @returns the Markdown.
 */
export function serializeProsemirror(content: ProsemirrorData): string {
  return serializer.serialize(toNode({ content }));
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
 * Detects the language of content, as DocumentUpdateTextTask does, from at
 * least 50 characters of its plain text.
 *
 * @param content the ProseMirror content.
 * @returns the ISO 639-1 code of the language, or null if unknown.
 */
export async function detectLanguage(
  content: ProsemirrorData
): Promise<string | null> {
  // Loaded lazily to keep the language-detection corpus off the startup path.
  const { franc } = await import("franc");
  const language = franc(prosemirrorToPlainText(content), { minLength: 50 });
  return iso6393To1(language) ?? null;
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
 * Renders content as the static HTML article that share pages give bots,
 * as DocumentHelper.toStaticHTML: without comment marks, under the title
 * and with the heading prefix applied.
 *
 * @param content the ProseMirror content.
 * @param options the title and heading prefix.
 * @returns the HTML.
 */
export function prosemirrorToStaticHTML(
  content: ProsemirrorData,
  options: Pick<HTMLOptions, "title" | "headingPrefix"> = {}
): Promise<string> {
  // Marks are removed from a copy, removeMarks changes JSON it is given.
  const node = Node.fromJSON(
    schema,
    ProsemirrorHelper.removeMarks(toNode({ content }), ["comment"])
  );
  return ProsemirrorHelper.toStaticHTML(node, options);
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
  return {
    content: doc.toJSON() as ProsemirrorData,
    text,
    state: applyToState(update.state, doc),
  };
}

/** A document restored to a revision, for documents.restore. */
export interface RevisionRestore {
  /** The document's collaborative state, base64 encoded, if it has any. */
  state?: string | null;
  /** The revision. */
  revision: DocumentSource;
}

/**
 * Restores a document to a revision, like Document.restoreFromRevision: the
 * revision's content in the editor's normalized form, its Markdown, and the
 * document's state changed to it with a single change, so open editors
 * receive it.
 *
 * @param restore the document's state and the revision.
 * @returns the new content and Markdown text, and state if the document had state.
 */
export function restoreRevision(restore: RevisionRestore): {
  content: ProsemirrorData;
  text: string;
  state?: string;
} {
  const revision = toNode(restore.revision);

  // match the editor's normalized form so open editors do not repair it
  const doc = withTrailingNode(revision);
  return {
    content: doc.toJSON() as ProsemirrorData,
    text: ProsemirrorHelper.toMarkdown(revision),
    state: applyToState(restore.state, doc),
  };
}

/** A template and the user a document is created from it for. */
export interface TemplateApplication {
  /** The template's stored content. */
  template: DocumentSource;
  /** The template's title. */
  title: string;
  /** The user whose name and language fill in the variables. */
  user: { name: string; language: string | null };
}

/**
 * Fills in a template's {date}, {time}, {datetime} and {author} variables
 * for a new document, as documentCreator does with
 * TextHelper.replaceTemplateVariables and
 * ProsemirrorHelper.replaceTemplateVariables. Dates and times are formatted
 * in the user's language, in this process's time zone.
 * The template's content, when given, is changed in place.
 *
 * @param application the template and the user.
 * @returns the document's title, content and Markdown text.
 */
export function applyTemplate(application: TemplateApplication): {
  title: string;
  content: ProsemirrorData;
  text: string;
} {
  const { template, user } = application;

  // DocumentHelper.toJSON returns stored content as it is. It is filled in
  // where it is, as it was parsed from this request alone.
  const data: ProsemirrorData = template.content ?? toNode(template).toJSON();
  const content = SharedProsemirrorHelper.replaceTemplateVariables(data, user);
  return {
    title: TextHelper.replaceTemplateVariables(application.title, user),
    content,
    text: prosemirrorToMarkdown(content),
  };
}

/**
 * Converts a file to a document, the half of documentImporter before images
 * are copied to attachments, which the Go server does before calling
 * serializeImport.
 *
 * @param data the file.
 * @param fileName the file's name, with its extension.
 * @param mimeType the file's mime type.
 * @returns the content, and the title and icon.
 */
export async function convertImport(
  data: Buffer,
  fileName: string,
  mimeType: string
): Promise<{ content: ProsemirrorData; title: string; icon?: string }> {
  const { doc, title, icon } = await convertForImport({
    content: data,
    fileName,
    mimeType,
  });
  return { content: doc.toJSON(), title, icon };
}

/**
 * The transformDocument overrides of the importers that extend
 * MarkdownAPIImportTask, by the name the Go server sends.
 */
export const documentTransforms: Record<string, (doc: Node) => Node> = {
  slab: convertSlabFileLinks,
};

/** Options of convertDocument. */
export interface ConvertOptions {
  /** Whether a leading H1 heading becomes the title. */
  extractTitle: boolean;
  /** The name of a transform in documentTransforms to apply. */
  transform?: string;
}

/**
 * Converts a file to a document with DocumentConverter, as the Markdown
 * importer does for each page of an archive (MarkdownAPIImportTask), then
 * applies the importer's transformDocument.
 *
 * @param data the file.
 * @param fileName the file's name, with its extension.
 * @param mimeType the file's mime type.
 * @param options whether to extract the title, and the transform.
 * @returns the content, and the title and icon, empty when the file has none.
 */
export async function convertDocument(
  data: Buffer,
  fileName: string,
  mimeType: string,
  { extractTitle, transform }: ConvertOptions
): Promise<{ content: ProsemirrorData; title: string; icon?: string }> {
  const { doc, title, icon } = await DocumentConverter.convert(
    data,
    fileName,
    mimeType,
    { extractTitle }
  );
  const transformed = transform ? documentTransforms[transform](doc) : doc;
  return { content: transformed.toJSON(), title, icon };
}

/**
 * Serializes imported content, the half of documentImporter after images
 * are copied: its Markdown text, and its collaborative state.
 *
 * @param content the imported content.
 * @param title the document's title, for the error when it is too large.
 * @returns the text, and the state base64 encoded.
 */
export function serializeImport(
  content: ProsemirrorData,
  title: string
): { text: string; state: string } {
  const { text, state } = serializeForImport(toNode({ content }), title);
  return { text, state: state.toString("base64") };
}

/**
 * Changes a collaborative state to doc with a single change.
 *
 * @param state the state, base64 encoded, if there is one.
 * @param doc the new document.
 * @returns the new state, base64 encoded, or undefined without a state.
 */
function applyToState(
  state: string | null | undefined,
  doc: Node
): string | undefined {
  return state
    ? Buffer.from(
        MarkdownEditHelper.applyToState(Buffer.from(state, "base64"), doc)
      ).toString("base64")
    : undefined;
}
