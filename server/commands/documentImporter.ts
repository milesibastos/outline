import mime from "mime-types";
import { truncate } from "es-toolkit/compat";
import type { Node } from "prosemirror-model";
import type { ProsemirrorData } from "@shared/types";
import { DocumentValidation } from "@shared/validations";
import { serializer } from "@server/editor";
import { traceFunction } from "@server/logging/tracing";
import type { User } from "@server/models";
import { ProsemirrorHelper } from "@server/models/helpers/ProsemirrorHelper";
import type { Context } from "@server/types";
import { DocumentConverter } from "@server/converters/DocumentConverter";
import { InvalidRequestError } from "../errors";

type Props = {
  user: User;
  mimeType: string;
  fileName: string;
  content: Buffer | string;
  ctx: Context;
};

type ImportResult = {
  icon?: string;
  text: string;
  title: string;
  state: Buffer;
};

/**
 * Converts document content to state and validates size constraints.
 *
 * @param content The document content as Prosemirror JSON.
 * @param title The document title (used in error messages).
 * @returns The Y.Doc state buffer.
 */
function convertToState(content: ProsemirrorData, title: string): Buffer {
  const ydoc = ProsemirrorHelper.toYDoc(content);
  const state = ProsemirrorHelper.toState(ydoc);

  if (state.length > DocumentValidation.maxStateLength) {
    throw InvalidRequestError(
      `The document "${title}" is too large to import, please reduce the length and try again`
    );
  }

  return state;
}

/**
 * Converts a file to a document, the half of the import that runs before
 * images are copied: its content, and its title, from the file or else its
 * name without the extension, truncated.
 *
 * @param props the file.
 * @param props.content the content of the file.
 * @param props.fileName the name of the file, including extension.
 * @param props.mimeType the mime type of the file.
 * @returns the document, its title and its icon.
 */
export async function convertForImport({
  content,
  fileName,
  mimeType,
}: Pick<Props, "content" | "fileName" | "mimeType">): Promise<{
  doc: Node;
  title: string;
  icon?: string;
}> {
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

  // Convert document using unified converter
  const {
    doc,
    title: extractedTitle,
    icon,
  } = await DocumentConverter.convert(content, fileName, mimeType);

  // Use extracted title or fall back to filename, truncated
  const title = truncate(extractedTitle || fileTitle, {
    length: DocumentValidation.maxTitleLength,
  });

  return { doc, title, icon };
}

/**
 * Serializes an imported document, the half of the import that runs after
 * images are copied: its Markdown text, and its state, which must fit
 * DocumentValidation.maxStateLength.
 *
 * @param doc the imported document.
 * @param title the document title (used in error messages).
 * @returns the text and the Y.Doc state buffer.
 */
export function serializeForImport(
  doc: Node,
  title: string
): { text: string; state: Buffer } {
  // Serialize final text and handle empty documents
  let text = serializer.serialize(doc).trim();
  // Empty paragraphs serialize to escaped newlines/backslashes, treat as empty
  if (/^[\\\s]*$/.test(text)) {
    text = "";
  }

  const state = convertToState(doc.toJSON() as ProsemirrorData, title);
  return { text, state };
}

async function documentImporter({
  mimeType,
  fileName,
  content,
  user,
  ctx,
}: Props): Promise<ImportResult> {
  const { doc, title, icon } = await convertForImport({
    content,
    fileName,
    mimeType,
  });

  // Replace external images with attachments
  const processedDoc = await ProsemirrorHelper.replaceImagesWithAttachments(
    ctx,
    doc,
    user
  );

  const { text, state } = serializeForImport(processedDoc, title);
  return { text, state, title, icon };
}

export default traceFunction({
  spanName: "documentImporter",
})(documentImporter);
