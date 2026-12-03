import path from "node:path";
import type { Node } from "prosemirror-model";
import { Fragment } from "prosemirror-model";

/*
 * The transformDocument of SlabAPIImportTask
 * (plugins/slab/server/tasks/SlabAPIImportTask.ts), copied here because that
 * module extends the import tasks, which load the database. Keep the two in
 * step: slab.test.ts checks that they give the same documents.
 */

/**
 * Whether a URL points at a file hosted by Slab. Uploaded files are served
 * from Slab's static hosts, or from the team's own subdomain with a signed
 * `jwt` query parameter.
 *
 * @param href the link destination.
 * @returns true when the URL is a Slab-hosted file.
 */
export function isSlabFileUrl(href: string): boolean {
  let url: URL;
  try {
    url = new URL(href);
  } catch {
    return false;
  }

  if (url.protocol !== "https:" && url.protocol !== "http:") {
    return false;
  }

  const host = url.hostname;
  if (
    host === "slabstatic.com" ||
    host.endsWith(".slabstatic.com") ||
    host === "static.slab.com"
  ) {
    return true;
  }

  return host.endsWith(".slab.com") && url.searchParams.has("jwt");
}

/**
 * Converts links to Slab-hosted files into attachment nodes so the import
 * pipeline downloads and re-hosts them. The file links in a paragraph or
 * heading are added as attachment blocks after it, and the link text stays in
 * it as plain text. A paragraph that holds only file links is removed.
 *
 * @param doc the converted ProseMirror document.
 * @returns the document with Slab file links replaced by attachments.
 */
export function convertSlabFileLinks(doc: Node): Node {
  const { schema } = doc.type;
  const attachmentType = schema.nodes.attachment;
  const linkType = schema.marks.link;
  if (!attachmentType || !linkType) {
    return doc;
  }

  const transformTextblock = (node: Node, keepText: boolean): Node[] => {
    // Link text by href, so a link split over several text nodes (e.g. by
    // bold text) gives one attachment.
    const files = new Map<string, string>();
    const remaining: Node[] = [];
    let hasOtherContent = false;

    node.content.forEach((child) => {
      const link = child.isText ? linkType.isInSet(child.marks) : undefined;
      const href = link ? String(link.attrs.href ?? "") : "";

      if (!link || !isSlabFileUrl(href)) {
        remaining.push(child);
        hasOtherContent ||= !child.isText || !!child.text?.trim();
        return;
      }

      const text = child.text ?? "";
      files.set(href, (files.get(href) ?? "") + text);

      const marks = link.removeFromSet(child.marks);
      remaining.push(
        text.trim() === href
          ? schema.text(attachmentTitle("", href), marks)
          : child.mark(marks)
      );
    });

    if (files.size === 0) {
      return [node];
    }

    const attachments = Array.from(files, ([href, text]) =>
      attachmentType.create({
        href,
        title: attachmentTitle(text, href),
        size: 0,
      })
    );

    return hasOtherContent || keepText
      ? [node.copy(Fragment.fromArray(remaining)), ...attachments]
      : attachments;
  };

  const transformContent = (parent: Node): Fragment => {
    const build = (keepText: boolean) => {
      const nodes: Node[] = [];
      parent.content.forEach((node) => {
        if (node.type.name === "paragraph" || node.type.name === "heading") {
          nodes.push(
            ...transformTextblock(
              node,
              keepText || node.type.name === "heading"
            )
          );
        } else {
          nodes.push(node.isLeaf ? node : node.copy(transformContent(node)));
        }
      });
      return Fragment.fromArray(nodes);
    };

    const content = build(false);
    if (parent.type.validContent(content)) {
      return content;
    }

    // Some containers require a leading text block (e.g. a toggle block's
    // summary), so keep the link text in place and add the attachments after.
    const kept = build(true);
    return parent.type.validContent(kept) ? kept : parent.content;
  };

  return doc.copy(transformContent(doc));
}

function attachmentTitle(text: string, href: string): string {
  let fileName = "";
  try {
    fileName = decodeURIComponent(path.posix.basename(new URL(href).pathname));
  } catch {
    // Use the link text or the default title.
  }

  const trimmed = text.trim();
  if (!trimmed || trimmed === href) {
    return fileName || "attachment";
  }

  // Keep the file extension when the link text has none, e.g. "org chart".
  const ext = path.extname(fileName);
  return ext && !path.extname(trimmed) ? `${trimmed}${ext}` : trimmed;
}
