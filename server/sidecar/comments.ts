import { Node } from "prosemirror-model";
import type { ProsemirrorData } from "@shared/types";
import type { CommentMark } from "@shared/utils/ProsemirrorHelper";
import { ProsemirrorHelper as SharedProsemirrorHelper } from "@shared/utils/ProsemirrorHelper";
import { CommentValidation } from "@shared/validations";
import { ValidationError } from "@server/errors";
import { commentParser, commentSchema, schema } from "@server/editor";
import { ProsemirrorHelper } from "@server/models/helpers/ProsemirrorHelper";
import type { DocumentSource } from "./content";
import { toNode } from "./content";

/**
 * Comment content for the Go server's comments.* endpoints: the parts of
 * the comment routes, the Comment model and the comment presenter that need
 * the editor schema.
 */

/** A comment's content, as one of the forms comments.create accepts. */
export interface CommentInput {
  /** ProseMirror data, validated against the comment schema when sent. */
  data?: ProsemirrorData | null;
  /** Markdown, parsed with the comment parser. Takes precedence over data. */
  text?: string | null;
}

/**
 * Turns the text or data of a comment request into the comment's data, like
 * the comment routes do: text is parsed with the comment parser, data must
 * be a valid, non-empty document of the comment schema (ProsemirrorSchema).
 * The plain text length is then checked like the Comment model's TextLength
 * validator.
 *
 * @param input the text or data sent.
 * @returns the comment data.
 * @throws ValidationError when the data is invalid, empty or too long.
 */
export function prepareComment(input: CommentInput): {
  data: ProsemirrorData;
} {
  // The request schema validates data whenever it is sent, text or not.
  if (input.data !== undefined) {
    try {
      const node = Node.fromJSON(commentSchema, input.data);
      node.check();
      if (SharedProsemirrorHelper.isEmpty(node, commentSchema)) {
        throw new Error("empty");
      }
    } catch {
      throw ValidationError("data: Invalid data");
    }
  }
  const data: ProsemirrorData | null | undefined = input.text
    ? commentParser.parse(input.text).toJSON()
    : input.data;
  if (!data) {
    throw ValidationError("One of data or text is required");
  }

  let text: string;
  try {
    text = SharedProsemirrorHelper.toPlainText(Node.fromJSON(schema, data));
  } catch {
    throw ValidationError("Invalid data (data)");
  }
  if (Array.from(text).length > CommentValidation.maxLength) {
    throw ValidationError(
      `Comment must be less than ${CommentValidation.maxLength} characters (data)`
    );
  }
  return { data };
}

/** Where to anchor a new inline comment in a document. */
export interface CommentAnchor extends DocumentSource {
  /** The id of the new comment. */
  commentId: string;
  /** The user creating the comment. */
  userId: string;
  /** Plain text to anchor the comment to, see comments.create. */
  anchorText?: string | null;
  /** Text just before anchorText, to pick one of several occurrences. */
  anchorPrefix?: string | null;
  /** Text just after anchorText, to pick one of several occurrences. */
  anchorSuffix?: string | null;
  /** The hash of a node to anchor the comment to (getNodeHash). */
  anchorNodeId?: string | null;
}

/**
 * Adds the comment mark of a new inline comment to a document, like
 * comments.create does with anchorText or anchorNodeId. A document without
 * collaborative state gets state built from its content first
 * (DocumentHelper.toState).
 *
 * @param anchor the document and where to anchor the comment.
 * @returns the new state, base64 encoded, and content, or nulls when the
 * mark could not be applied.
 * @throws ValidationError when the anchor is not found in the document.
 */
export function anchorComment(anchor: CommentAnchor): {
  state: string | null;
  content: ProsemirrorData | null;
} {
  const docState = anchor.state
    ? Buffer.from(anchor.state, "base64")
    : ProsemirrorHelper.toState(
        ProsemirrorHelper.toYDoc(anchor.content ?? anchor.text ?? "")
      );

  const updated = anchor.anchorText
    ? ProsemirrorHelper.applyCommentMarkByText({
        docState,
        anchorText: anchor.anchorText,
        commentId: anchor.commentId,
        userId: anchor.userId,
        prefix: anchor.anchorPrefix ?? undefined,
        suffix: anchor.anchorSuffix ?? undefined,
      })
    : anchor.anchorNodeId
      ? ProsemirrorHelper.applyCommentMarkByNode({
          docState,
          anchorNodeId: anchor.anchorNodeId,
          commentId: anchor.commentId,
          userId: anchor.userId,
        })
      : null;

  return updated
    ? { state: updated.state.toString("base64"), content: updated.content }
    : { state: null, content: null };
}

/**
 * Returns the comment marks of a document, with the text each one covers,
 * like DocumentHelper.getCommentMarks. The comment presenter joins the
 * texts of a comment's marks into its anchorText.
 *
 * @param source the stored document.
 * @returns the comment marks.
 */
export function commentMarks(source: DocumentSource): CommentMark[] {
  return SharedProsemirrorHelper.getComments(toNode(source));
}
