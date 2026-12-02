import { isEqual, omit } from "es-toolkit/compat";
import { Fragment, type Node, type NodeType } from "prosemirror-model";
import { updateYFragment } from "y-prosemirror";
import * as Y from "yjs";
import { withTrailingNode } from "@shared/editor/lib/trailingNode";
import { TextEditMode } from "@shared/types";
import { parser, serializer, schema } from "@server/editor";
import { ValidationError } from "@server/errors";
import { ProsemirrorHelper } from "./ProsemirrorHelper";

/** Maps a range of text-content offsets to ProseMirror Fragment offsets. */
interface InlineSegment {
  textFrom: number;
  textTo: number;
  pmFrom: number;
  pmTo: number;
  /** Whether this segment is an atom node whose text length differs from nodeSize. */
  isAtom?: boolean;
}

/** Context for a patch operation, shared across surgical patch methods. */
interface PatchContext {
  /** The full document markdown string. */
  markdown: string;
  /** Start of the findText match in the markdown. */
  matchIndex: number;
  /** End of the findText match in the markdown. */
  matchEnd: number;
  /** Start of the target node's markdown in the full string. */
  nodeMdFrom: number;
  /** End of the target node's markdown in the full string. */
  nodeMdTo: number;
  /** The markdown replacement text. */
  replacementText: string;
}

/**
 * Applies Markdown edits to Prosemirror documents and their collaborative
 * state. It does not depend on models, so the collaboration sidecar, which
 * runs without a database, can use it as well as DocumentHelper.
 */
export class MarkdownEditHelper {
  /**
   * Applies the given Markdown to a document.
   *
   * @param current returns the current content of the document, called only
   * when the edit mode or mention attribution needs it.
   * @param text the markdown to apply.
   * @param editMode the edit mode to use: "replace" (default), "append", "prepend", or "patch".
   * @param findText the markdown text to find when using "patch" edit mode.
   * @param actorId the authenticated writer to attribute new mentions to.
   * @returns the new content, normalized as the editor would, and its Markdown.
   */
  static apply(
    current: () => Node,
    text: string,
    editMode: TextEditMode = TextEditMode.Replace,
    findText?: string,
    actorId?: string
  ): { doc: Node; text: string } {
    let currentDoc: Node | undefined;
    const existing = () => (currentDoc ??= current());
    const previousDoc = actorId ? existing() : undefined;
    let doc: Node;

    if (editMode === TextEditMode.Patch) {
      if (!findText) {
        throw ValidationError(
          "findText is required when using patch edit mode"
        );
      }

      const existingDoc = existing();
      const { markdown, blockMap } =
        serializer.serializeWithPositions(existingDoc);

      const matchIndex = markdown.indexOf(findText);
      if (matchIndex === -1) {
        throw ValidationError(
          "The specified text was not found in the document"
        );
      }
      const matchEnd = matchIndex + findText.length;

      // Find which top-level blocks overlap the matched range
      const affected = blockMap.filter(
        (b) => b.mdTo > matchIndex && b.mdFrom < matchEnd
      );

      if (affected.length === 0) {
        throw ValidationError(
          "Could not map the matched text to document content"
        );
      }

      const pmFrom = affected[0].pmFrom;
      const pmTo = affected[affected.length - 1].pmTo;

      // Try a surgical patch that preserves sibling nodes and their rich
      // content. Falls back to a full markdown re-parse of the affected
      // blocks when a surgical patch is not possible.
      const patch: PatchContext = {
        markdown,
        matchIndex,
        matchEnd,
        nodeMdFrom: affected[0].mdFrom,
        nodeMdTo: affected[0].mdTo,
        replacementText: text,
      };

      const surgicalResult =
        affected.length === 1
          ? MarkdownEditHelper.trySurgicalPatch(
              existingDoc,
              pmFrom,
              pmTo,
              patch
            )
          : undefined;

      if (surgicalResult) {
        doc = surgicalResult;
      } else {
        const regionMdFrom = affected[0].mdFrom;
        const regionMdTo = affected[affected.length - 1].mdTo;
        const regionMarkdown = markdown.slice(regionMdFrom, regionMdTo);
        const localMatchStart = matchIndex - regionMdFrom;
        const localMatchEnd = matchEnd - regionMdFrom;
        const modifiedRegion =
          regionMarkdown.slice(0, localMatchStart) +
          text +
          regionMarkdown.slice(localMatchEnd);
        const newContent = parser.parse(modifiedRegion);

        const before = existingDoc.content.cut(0, pmFrom);
        const after = existingDoc.content.cut(pmTo);
        doc = existingDoc.copy(before.append(newContent.content).append(after));
      }
    } else if (editMode === TextEditMode.Append) {
      const existingDoc = existing();
      const newDoc = parser.parse(text);
      const lastChild = existingDoc.lastChild;
      const firstChild = newDoc.firstChild;

      if (
        !text.match(/^\s*\n/) &&
        lastChild &&
        firstChild &&
        lastChild.type.name === "paragraph" &&
        firstChild.type.name === "paragraph"
      ) {
        const mergedPara = lastChild.copy(
          lastChild.content.append(firstChild.content)
        );
        doc = existingDoc.copy(
          existingDoc.content
            .cut(0, existingDoc.content.size - lastChild.nodeSize)
            .append(Fragment.from(mergedPara))
            .append(newDoc.content.cut(firstChild.nodeSize))
        );
      } else {
        doc = existingDoc.copy(existingDoc.content.append(newDoc.content));
      }
    } else if (editMode === TextEditMode.Prepend) {
      const existingDoc = existing();
      const newDoc = parser.parse(text);
      const lastChild = newDoc.lastChild;
      const firstChild = existingDoc.firstChild;

      if (
        !text.slice(text.trimEnd().length).includes("\n") &&
        lastChild &&
        firstChild &&
        lastChild.type.name === "paragraph" &&
        firstChild.type.name === "paragraph"
      ) {
        const mergedPara = lastChild.copy(
          lastChild.content.append(firstChild.content)
        );
        doc = existingDoc.copy(
          newDoc.content
            .cut(0, newDoc.content.size - lastChild.nodeSize)
            .append(Fragment.from(mergedPara))
            .append(existingDoc.content.cut(firstChild.nodeSize))
        );
      } else {
        doc = existingDoc.copy(newDoc.content.append(existingDoc.content));
      }
    } else {
      doc = parser.parse(text);
    }

    if (actorId) {
      doc = ProsemirrorHelper.assignMentionActors(doc, actorId, previousDoc);
    }
    doc = ProsemirrorHelper.assignMissingIds(doc);
    const markdown = serializer.serialize(doc);

    // Match the editor's normalized form, so open editors do not write their
    // own repairs back in response to this change.
    return { doc: withTrailingNode(doc), text: markdown };
  }

  /**
   * Updates collaborative state to match the given content.
   *
   * @param state the current collaborative state.
   * @param doc the new content of the document.
   * @returns the updated collaborative state.
   */
  static applyToState(state: Uint8Array, doc: Node): Uint8Array {
    const ydoc = new Y.Doc();
    try {
      Y.applyUpdate(ydoc, state);
      const type = ydoc.get("default", Y.XmlFragment) as Y.XmlFragment;

      if (!type.doc) {
        throw new Error("type.doc not found");
      }

      // apply new document to existing ydoc
      updateYFragment(type.doc, type, doc, {
        mapping: new Map(),
        isOMark: new Map(),
      });

      return Y.encodeStateAsUpdate(ydoc);
    } finally {
      ydoc.destroy();
    }
  }

  /**
   * Attempt a surgical patch on a single affected top-level block. For
   * textblocks this does an inline replacement. For container nodes (lists,
   * blockquotes, etc.) it re-parses the container markdown with the
   * modification and merges with the original to preserve rich content in
   * unchanged children.
   *
   * @param existingDoc The full ProseMirror document.
   * @param pmFrom Start of the affected block in the document content.
   * @param pmTo End of the affected block in the document content.
   * @param patch The patch context.
   * @returns A new document Node on success, or undefined.
   */
  private static trySurgicalPatch(
    existingDoc: Node,
    pmFrom: number,
    pmTo: number,
    patch: PatchContext
  ): Node | undefined {
    const blockNode = existingDoc.nodeAt(pmFrom);
    if (!blockNode) {
      return undefined;
    }

    const patchedBlocks = MarkdownEditHelper.patchNode(blockNode, patch);

    if (!patchedBlocks) {
      return undefined;
    }

    const before = existingDoc.content.cut(0, pmFrom);
    const after = existingDoc.content.cut(pmTo);
    return existingDoc.copy(before.append(patchedBlocks).append(after));
  }

  /**
   * Recursively patch a single node. For textblocks, performs an inline
   * replacement. For container nodes, re-parses the container markdown with
   * the modification applied and preserves rich content in unchanged
   * children. The replacement may split the container or introduce blocks
   * that cannot live inside it, so the result is a fragment of one or more
   * top-level blocks.
   *
   * @param node The node to patch.
   * @param patch The patch context.
   * @returns The blocks that replace the node, or undefined to fall back.
   */
  private static patchNode(
    node: Node,
    patch: PatchContext
  ): Fragment | undefined {
    if (node.isTextblock) {
      const patched = MarkdownEditHelper.tryInlinePatch(node, patch);
      return patched ? Fragment.from(patched) : undefined;
    }

    const {
      markdown,
      matchIndex,
      matchEnd,
      nodeMdFrom,
      nodeMdTo,
      replacementText,
    } = patch;

    // Container node (list, blockquote, etc.): re-parse the container's
    // markdown with the modification applied, then merge with the original
    // to preserve rich content (comment marks, highlight colors, etc.) in
    // children whose text content did not change.
    const containerMd = markdown.slice(nodeMdFrom, nodeMdTo);
    const localStart = matchIndex - nodeMdFrom;
    const localEnd = matchEnd - nodeMdFrom;
    const modifiedMd =
      containerMd.slice(0, localStart) +
      replacementText +
      containerMd.slice(localEnd);

    const parsed = MarkdownEditHelper.joinAdjacentLists(
      parser.parse(modifiedMd.replace(/^\n+/, ""))
    );
    const blocks = MarkdownEditHelper.childrenOf(parsed);
    const containerIndex = blocks.findIndex(
      (child) => child.type === node.type
    );

    // The container itself is gone, there is no rich content to preserve so
    // the plain region re-parse in the caller is sufficient.
    if (containerIndex === -1) {
      return undefined;
    }

    // Parse the original (unmodified) container markdown to get a round-trip
    // baseline. This lets mergeNodes distinguish attrs that were intentionally
    // changed by the modification from attrs lost during markdown round-trip.
    const originalParsed = MarkdownEditHelper.joinAdjacentLists(
      parser.parse(containerMd.replace(/^\n+/, ""))
    );
    const roundTripped = MarkdownEditHelper.findChildOfType(
      originalParsed,
      node.type
    );

    blocks[containerIndex] = MarkdownEditHelper.mergeNodes(
      node,
      blocks[containerIndex],
      roundTripped
    );

    return Fragment.from(blocks);
  }

  /**
   * Join adjacent lists of the same kind into one, at every depth. Markdown
   * starts a new list when the marker or delimiter changes, but the
   * serializer normalizes both so such a change inside a patch must not split
   * the list. The start number of a split fragment only continues the
   * numbering, so it is ignored; lists that differ in any other attr, such
   * as a numeric list next to an alpha list, are kept separate.
   *
   * @param node The parsed node.
   * @returns The node with adjacent matching lists joined.
   */
  private static joinAdjacentLists(node: Node): Node {
    if (node.isTextblock || node.isLeaf) {
      return node;
    }

    const isSameList = (a: Node, b: Node) =>
      a.type === b.type &&
      a.type.isInGroup("list") &&
      isEqual(omit(a.attrs, ["order"]), omit(b.attrs, ["order"]));

    const children = MarkdownEditHelper.childrenOf(node).reduce<Node[]>(
      (joined, child) => {
        const current = MarkdownEditHelper.joinAdjacentLists(child);
        const previous = joined[joined.length - 1];
        if (previous && isSameList(previous, current)) {
          joined[joined.length - 1] = previous.copy(
            previous.content.append(current.content)
          );
        } else {
          joined.push(current);
        }
        return joined;
      },
      []
    );

    return node.copy(Fragment.from(children));
  }

  /**
   * Collect the direct children of a node into an array.
   *
   * @param node The parent node.
   * @returns The child nodes in document order.
   */
  private static childrenOf(node: Node): Node[] {
    const children: Node[] = [];
    node.forEach((child: Node) => children.push(child));
    return children;
  }

  /**
   * Find the first child of a parsed document that matches the given type.
   *
   * @param doc The parsed document to search.
   * @param type The node type to find.
   * @returns The first matching child, or undefined.
   */
  private static findChildOfType(doc: Node, type: NodeType): Node | undefined {
    return MarkdownEditHelper.childrenOf(doc).find(
      (child) => child.type === type
    );
  }

  /**
   * Recursively merge two structurally similar nodes. Children whose text
   * content is unchanged are kept from the original (preserving attributes
   * that cannot be represented in markdown, such as comment marks or
   * highlight colors). Children whose content changed use the updated version.
   * Children may have been added or removed; the runs at the start and end
   * that match the round-trip baseline anchor the merge so only the changed
   * middle is compared pairwise.
   *
   * @param original The original node with rich content to preserve.
   * @param updated The re-parsed node with the modification applied.
   * @param roundTripped The original node after a markdown round-trip, used
   *   to distinguish intentional attr changes from round-trip losses.
   * @returns The merged node.
   */
  private static mergeNodes(
    original: Node,
    updated: Node,
    roundTripped?: Node
  ): Node {
    if (original.isTextblock || original.isLeaf) {
      return updated;
    }

    const oldChildren = MarkdownEditHelper.childrenOf(original);
    const newChildren = MarkdownEditHelper.childrenOf(updated);
    const rtChildren = roundTripped
      ? MarkdownEditHelper.childrenOf(roundTripped)
      : [];

    // Children that equal the round-trip baseline were not touched by the
    // patch. Only align on them when the baseline mirrors the original.
    const maxShared =
      rtChildren.length === oldChildren.length
        ? Math.min(oldChildren.length, newChildren.length)
        : 0;

    let prefix = 0;
    while (prefix < maxShared && newChildren[prefix].eq(rtChildren[prefix])) {
      prefix++;
    }

    let suffix = 0;
    while (
      suffix < maxShared - prefix &&
      newChildren[newChildren.length - 1 - suffix].eq(
        rtChildren[rtChildren.length - 1 - suffix]
      )
    ) {
      suffix++;
    }

    const merged = [
      ...oldChildren.slice(0, prefix),
      ...MarkdownEditHelper.mergeChildren(
        oldChildren.slice(prefix, oldChildren.length - suffix),
        newChildren.slice(prefix, newChildren.length - suffix),
        rtChildren.slice(prefix, rtChildren.length - suffix)
      ),
      ...oldChildren.slice(oldChildren.length - suffix),
    ];

    // Merge container attrs so markdown-driven changes (e.g. ordered list
    // order/listStyle) are applied while preserving non-markdown attrs.
    const mergedAttrs = MarkdownEditHelper.mergeAttrs(
      original,
      updated,
      roundTripped
    );

    return original.type.create(
      mergedAttrs,
      Fragment.from(merged),
      original.marks
    );
  }

  /**
   * Merge two child lists pairwise. When the lists differ in length or a
   * pair differs in type there is no positional correspondence, so the
   * re-parsed children are used as-is.
   *
   * @param oldChildren The original children with rich content to preserve.
   * @param newChildren The re-parsed children with the modification applied.
   * @param rtChildren The original children after a markdown round-trip.
   * @returns The merged children.
   */
  private static mergeChildren(
    oldChildren: Node[],
    newChildren: Node[],
    rtChildren: Node[]
  ): Node[] {
    if (oldChildren.length !== newChildren.length) {
      return newChildren;
    }

    const merged: Node[] = [];
    for (let i = 0; i < oldChildren.length; i++) {
      const oldChild = oldChildren[i];
      const newChild = newChildren[i];
      const rtChild = rtChildren[i];

      if (oldChild.type !== newChild.type) {
        return newChildren;
      }

      const textSame = oldChild.textContent === newChild.textContent;

      if (textSame && oldChild.sameMarkup(newChild)) {
        // Compare against the round-tripped baseline: when the
        // updated child is identical to a plain round-trip of the original,
        // the patch did not touch it
        if (!rtChild || newChild.eq(rtChild)) {
          merged.push(oldChild);
        } else if (!oldChild.isTextblock && !oldChild.isLeaf) {
          // Container child changed deeper down — recurse to preserve rich
          // content in the parts that did not change.
          merged.push(
            MarkdownEditHelper.mergeNodes(oldChild, newChild, rtChild)
          );
        } else {
          merged.push(newChild);
        }
      } else if (textSame) {
        // Attrs changed (e.g. checked state) but content same — merge attrs
        // so that non-markdown-representable values (colwidth, highlight
        // colors, etc.) are preserved from the original while intentional
        // changes from the re-parsed version are applied.
        const mergedAttrs = MarkdownEditHelper.mergeAttrs(
          oldChild,
          newChild,
          rtChild
        );
        merged.push(
          oldChild.type.create(mergedAttrs, oldChild.content, oldChild.marks)
        );
      } else if (!oldChild.isTextblock && !oldChild.isLeaf) {
        // Both are containers — recurse to preserve rich content deeper
        merged.push(MarkdownEditHelper.mergeNodes(oldChild, newChild, rtChild));
      } else {
        merged.push(newChild);
      }
    }

    return merged;
  }

  /**
   * Merge attrs from an original and re-parsed node. When a round-tripped
   * baseline is available, attrs whose updated value matches the round-trip
   * value are considered unchanged (possibly lost in the round-trip) and the
   * original is preserved. Attrs that differ from the round-trip baseline
   * were intentionally changed and the updated value is used.
   *
   * @param original The original node with potentially rich attrs.
   * @param updated The re-parsed node with the modification applied.
   * @param roundTripped The original node after a markdown round-trip.
   * @returns The merged attrs object.
   */
  private static mergeAttrs(
    original: Node,
    updated: Node,
    roundTripped?: Node
  ): Record<string, unknown> {
    if (!roundTripped) {
      return updated.attrs;
    }

    const result: Record<string, unknown> = {};
    for (const key of Object.keys(original.attrs)) {
      const newVal = updated.attrs[key];
      const oldVal = original.attrs[key];
      const rtVal = roundTripped.attrs[key];

      // If the updated value matches what a round-trip of the original
      // produces, the modification did not change this attr — preserve the
      // original (which may have richer data lost in markdown round-trip).
      if (JSON.stringify(newVal) === JSON.stringify(rtVal)) {
        result[key] = oldVal;
      } else {
        result[key] = newVal;
      }
    }
    return result;
  }

  /**
   * Attempt an inline-level patch within a single textblock node. Returns the
   * patched block node on success, or undefined if an inline patch is not
   * possible and the caller should fall back to block-level replacement.
   *
   * @param blockNode The textblock node containing the match.
   * @param patch The patch context.
   * @returns The patched block node, or undefined.
   */
  private static tryInlinePatch(
    blockNode: Node,
    patch: PatchContext
  ): Node | undefined {
    const {
      markdown,
      matchIndex,
      matchEnd,
      nodeMdFrom,
      nodeMdTo,
      replacementText,
    } = patch;
    // Strip the leading block separator (newlines) to get the block's own
    // markdown content and the offset of that content within the full string.
    const blockMdRaw = markdown.slice(nodeMdFrom, nodeMdTo);
    const separatorLen =
      blockMdRaw.length - blockMdRaw.replace(/^\n+/, "").length;
    const contentMdStart = nodeMdFrom + separatorLen;

    // Positions of the match relative to the block's content markdown.
    const localMdFrom = matchIndex - contentMdStart;
    const localMdTo = matchEnd - contentMdStart;

    if (localMdFrom < 0) {
      return undefined;
    }

    // Build a map from text-content offset to PM Fragment offset by walking
    // the block's inline children. For text nodes each character maps 1:1;
    // for atom inline nodes (images, mentions) the nodeSize may differ from
    // the text they contribute.
    const blockText = blockNode.textContent;
    const segments: InlineSegment[] = [];
    let textOffset = 0;

    blockNode.forEach((child: Node, offset: number) => {
      const childTextLen = child.isText
        ? child.text!.length
        : child.type.spec.leafText
          ? (child.type.spec.leafText as (n: Node) => string)(child).length
          : 0;

      segments.push({
        textFrom: textOffset,
        textTo: textOffset + childTextLen,
        pmFrom: offset,
        pmTo: offset + child.nodeSize,
        isAtom: !child.isText && childTextLen !== child.nodeSize,
      });
      textOffset += childTextLen;
    });

    // Map the match to text-content positions. When the block's markdown
    // equals its plain text, markdown offsets map 1:1. When they differ
    // (atoms like mentions, or formatting marks), locate the match in the
    // block's textContent directly.
    let localTextFrom = localMdFrom;
    let localTextTo = localMdTo;

    const contentMd = markdown.slice(
      contentMdStart,
      contentMdStart + blockText.length
    );
    if (contentMd !== blockText) {
      const findStr = markdown.slice(matchIndex, matchEnd);
      const textIdx = blockText.indexOf(findStr);
      if (textIdx < 0) {
        return undefined;
      }
      localTextFrom = textIdx;
      localTextTo = textIdx + findStr.length;
    }

    // Atom inline nodes (mentions, images) have text representations that
    // don't map 1:1 to PM offsets. Only bail when atoms overlap the match
    // range — atoms outside the range are safely preserved by the splice.
    const hasOverlappingAtom = segments.some(
      (seg) =>
        seg.isAtom && seg.textTo > localTextFrom && seg.textFrom < localTextTo
    );
    if (hasOverlappingAtom) {
      return undefined;
    }

    // Resolve text-content positions to PM Fragment positions.
    const pmInlineFrom = MarkdownEditHelper.textToPmOffset(
      segments,
      localTextFrom
    );
    const pmInlineTo = MarkdownEditHelper.textToPmOffset(segments, localTextTo);

    if (pmInlineFrom < 0 || pmInlineTo < 0) {
      return undefined;
    }

    const replacementContent = MarkdownEditHelper.inlineReplacementContent(
      blockNode,
      replacementText
    );

    if (!replacementContent) {
      return undefined;
    }

    // Splice: keep inline content before match + replacement + after match.
    const inlineBefore = blockNode.content.cut(0, pmInlineFrom);
    const inlineAfter = blockNode.content.cut(pmInlineTo);
    const content = inlineBefore.append(replacementContent).append(inlineAfter);

    if (!blockNode.type.validContent(content)) {
      return undefined;
    }

    return blockNode.copy(content);
  }

  /**
   * Build the inline content that replaces a match inside a textblock. Code
   * blocks take the replacement verbatim. Other textblocks parse it as
   * markdown, and use the raw string when the result is plain text so that
   * whitespace is kept.
   *
   * @param blockNode The textblock node containing the match.
   * @param replacementText The replacement text.
   * @returns The inline content, or undefined if the replacement is not a
   *   single textblock.
   */
  private static inlineReplacementContent(
    blockNode: Node,
    replacementText: string
  ): Fragment | undefined {
    if (blockNode.type.spec.code) {
      return replacementText
        ? Fragment.from(schema.text(replacementText))
        : Fragment.empty;
    }

    // Multi-block or non-textblock content falls back to block-level
    // replacement rather than being silently truncated.
    const parsed = parser.parse(replacementText);
    const firstBlock = parsed.firstChild;

    if (parsed.childCount !== 1 || !firstBlock?.isTextblock) {
      return undefined;
    }

    if (
      firstBlock.content.childCount === 1 &&
      firstBlock.firstChild?.isText &&
      !firstBlock.firstChild.marks.length
    ) {
      return Fragment.from(schema.text(replacementText));
    }

    return firstBlock.content;
  }

  /**
   * Convert a text-content offset to a ProseMirror Fragment offset using a
   * pre-built segment map.
   *
   * @param segments The segment map from text offsets to PM offsets.
   * @param textPos The text-content offset to convert.
   * @returns The corresponding PM Fragment offset, or -1.
   */
  private static textToPmOffset(
    segments: InlineSegment[],
    textPos: number
  ): number {
    for (const seg of segments) {
      if (textPos >= seg.textFrom && textPos <= seg.textTo) {
        return seg.pmFrom + (textPos - seg.textFrom);
      }
    }
    if (segments.length > 0) {
      const last = segments[segments.length - 1];
      if (textPos >= last.textTo) {
        return last.pmTo;
      }
    }
    return -1;
  }
}
