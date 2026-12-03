import { differenceBy } from "es-toolkit/compat";
import type { Node } from "prosemirror-model";
import { ChangesetHelper } from "@shared/editor/lib/ChangesetHelper";
import type { ProsemirrorData } from "@shared/types";
import {
  clipDiffHTML,
  leadingSnippet,
  mentionSnippet,
} from "@server/emails/snippets";
import HTMLHelper from "@server/models/helpers/HTMLHelper";
import type { MentionAttrs } from "@server/models/helpers/ProsemirrorHelper";
import { ProsemirrorHelper } from "@server/models/helpers/ProsemirrorHelper";
import type { HTMLOptions } from "./content";
import { toNode } from "./content";

/**
 * Document content for the Go server's notification emails: the parts of
 * server/emails/snippets.ts and BaseEmail.htmlForData that need the editor.
 * The Go server loads the records, brings user mention labels up to date and
 * signs attachment URLs; the HTML comes back with its CSS inlined.
 */

/**
 * What to show of a document in an email: the whole content, as
 * htmlForData renders a comment; the first blocks (leadingSnippet) of a
 * published document; the block around the first new mention
 * (mentionSnippet); or the changes from before (diffSnippet) of an updated
 * document.
 */
export const emailSnippetKinds = [
  "content",
  "leading",
  "mention",
  "diff",
] as const;

export type EmailSnippetKind = (typeof emailSnippetKinds)[number];

/** A request for the HTML of document content in an email. */
export interface EmailSnippet {
  kind: EmailSnippetKind;

  /** The content to show: the document, revision or comment. */
  content: ProsemirrorData;

  /** The earlier content, for diff and mention. */
  before?: ProsemirrorData;

  /** The mentions to look for (type and modelId), for mention. */
  mention?: Partial<MentionAttrs>;

  /** Options for the HTML output: baseUrl and headingPrefix are used. */
  options?: HTMLOptions;
}

/**
 * Renders document content for an email, with its CSS inlined so that it
 * shows in as many email clients as possible.
 *
 * @param snippet what to render.
 * @returns the HTML, or undefined when there is nothing to show: no content,
 * no new mention, or no change.
 */
export async function emailSnippet(
  snippet: EmailSnippet
): Promise<string | undefined> {
  const html = await render(snippet);
  return html ? await HTMLHelper.inlineCSS(html) : undefined;
}

async function render({
  kind,
  content,
  before,
  mention,
  options,
}: EmailSnippet): Promise<string | undefined> {
  const baseUrl = options?.baseUrl;
  if (kind === "diff") {
    return diff(before, content, {
      baseUrl,
      headingPrefix: options?.headingPrefix,
    });
  }

  let node: Node | undefined = toNode({ content });
  if (kind === "leading") {
    node = leadingSnippet(node);
  } else if (kind === "mention") {
    node = newMentionSnippet(node, before, mention ?? {});
  }
  return node
    ? ProsemirrorHelper.toHTML(node, { centered: false, baseUrl })
    : undefined;
}

/**
 * The snippet around the first mention in doc that before did not have, as
 * DocumentMentionedEmail and GroupDocumentMentionedEmail choose it.
 *
 * @param doc the document or revision.
 * @param before the revision before it, if any.
 * @param filter the mentions to consider.
 * @returns the snippet, or undefined when there is no new mention.
 */
function newMentionSnippet(
  doc: Node,
  before: ProsemirrorData | undefined,
  filter: Partial<MentionAttrs>
) {
  const current = ProsemirrorHelper.parseMentions(doc, filter);
  const previous = before
    ? ProsemirrorHelper.parseMentions(toNode({ content: before }), filter)
    : [];
  const first = differenceBy(current, previous, "id")[0];
  return first ? mentionSnippet(doc, first) : undefined;
}

/**
 * diffSnippet on content: the changed parts of after and their context, or
 * undefined without a before or without changes.
 *
 * @param before the earlier content, if any.
 * @param after the newer content.
 * @param options options for the HTML output.
 * @returns the clipped diff HTML.
 */
async function diff(
  before: ProsemirrorData | undefined,
  after: ProsemirrorData,
  options: HTMLOptions
): Promise<string | undefined> {
  if (!before) {
    return undefined;
  }
  const changeset = ChangesetHelper.getChangeset(after, before);
  if (!changeset?.changes.length) {
    return undefined;
  }

  const html = await ProsemirrorHelper.toHTML(toNode({ content: after }), {
    ...options,
    centered: false,
    changes: changeset.changes,
  });
  return clipDiffHTML(html);
}
