import { Node } from "prosemirror-model";
import { prosemirrorToYDoc } from "y-prosemirror";
import * as Y from "yjs";
import type { ProsemirrorData } from "@shared/types";
import { ProsemirrorHelper as SharedProsemirrorHelper } from "@shared/utils/ProsemirrorHelper";
import { schema } from "@server/editor";
import { anchorComment, commentMarks, prepareComment } from "./comments";
import { stateToProsemirror } from "./content";

// Mirrors the content checks of server/routes/api/comments/comments.test.ts,
// which the Go server's comments.* endpoints delegate to these functions.

const paragraph = (...content: unknown[]) => ({
  type: "doc",
  content: [{ type: "paragraph", content }],
});

describe("prepareComment", () => {
  it("parses markdown text with the comment parser", () => {
    const { data } = prepareComment({
      text: "test\n\n- list item 1\n- list item 2",
    });
    expect(data.content?.[0].type).toEqual("paragraph");
    expect(data.content?.[0].content?.[0].text).toEqual("test");
    expect(data.content?.[1].type).toEqual("bullet_list");
  });

  it("parses inline formatting", () => {
    const { data } = prepareComment({ text: "Updated **text**" });
    const nodes = data.content?.[0].content ?? [];
    expect(nodes[0].text).toEqual("Updated ");
    expect(nodes[1].text).toEqual("text");
    expect(nodes[1].marks?.[0].type).toEqual("strong");
  });

  it("refuses empty data", () => {
    expect(() => prepareComment({ data: null })).toThrow("data: Invalid data");
    expect(() =>
      prepareComment({
        data: { type: "doc", content: [{ type: "paragraph" }] },
      })
    ).toThrow("data: Invalid data");
    expect(() => prepareComment({})).toThrow("One of data or text is required");
  });

  it("refuses data with only whitespace", () => {
    expect(() =>
      prepareComment({
        data: paragraph({ type: "text", text: "  \n\r\n" }) as ProsemirrorData,
      })
    ).toThrow("data: Invalid data");
  });

  it("allows images", () => {
    for (const src of [
      "https://example.com/image.png",
      "/api/attachments.redirect?id=1401323b-c4e2-40de-b172-e1668ec89111",
    ]) {
      const data = paragraph({
        type: "image",
        attrs: { src, alt: null },
      }) as ProsemirrorData;
      expect(prepareComment({ data }).data).toEqual(data);
    }
  });

  it("refuses invalid data", () => {
    expect(() =>
      prepareComment({ data: { type: "nonsense" } as ProsemirrorData })
    ).toThrow("data: Invalid data");
  });

  it("refuses rich formatting nodes", () => {
    expect(() =>
      prepareComment({
        data: {
          type: "doc",
          content: [
            {
              type: "heading",
              attrs: { level: 1 },
              content: [{ type: "text", text: "Heading" }],
            },
          ],
        },
      })
    ).toThrow("data: Invalid data");
  });

  it("validates data even when text is sent", () => {
    expect(() =>
      prepareComment({ text: "hi", data: { type: "nonsense" } as never })
    ).toThrow("data: Invalid data");
  });

  it("allows lists and mentions", () => {
    const list = {
      type: "doc",
      content: [
        {
          type: "bullet_list",
          content: [
            {
              type: "list_item",
              content: [
                {
                  type: "paragraph",
                  content: [{ type: "text", text: "Item 1" }],
                },
              ],
            },
          ],
        },
      ],
    } as ProsemirrorData;
    expect(prepareComment({ data: list }).data).toEqual(list);

    const mention = paragraph(
      { type: "text", text: "Hello " },
      {
        type: "mention",
        attrs: { type: "user", label: "Jane", modelId: "u1", id: "m1" },
      }
    ) as ProsemirrorData;
    expect(prepareComment({ data: mention }).data).toEqual(mention);
  });

  it("refuses comments over the maximum length", () => {
    expect(() => prepareComment({ text: "a".repeat(10_001) })).toThrow(
      "Comment must be less than 10000 characters (data)"
    );
    expect(() => prepareComment({ text: "a".repeat(10_000) })).not.toThrow();
  });
});

describe("anchorComment", () => {
  const imageAttrs = { src: "https://example.com/a.png" };
  const documentContent = {
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [{ type: "text", text: "The quick brown fox" }],
      },
      {
        type: "paragraph",
        content: [{ type: "image", attrs: imageAttrs }],
      },
    ],
  } as ProsemirrorData;
  const state = Buffer.from(
    Y.encodeStateAsUpdate(
      prosemirrorToYDoc(Node.fromJSON(schema, documentContent), "default")
    )
  ).toString("base64");
  const imageNodeId = SharedProsemirrorHelper.getNodeHash(
    Node.fromJSON(schema, documentContent).child(1).child(0)
  );
  const ids = { commentId: "comment-1", userId: "user-1" };

  it("anchors a comment to a node", () => {
    const updated = anchorComment({
      ...ids,
      state,
      anchorNodeId: imageNodeId,
    });
    const image = Node.fromJSON(schema, updated.content!).child(1).child(0);
    expect(image.attrs.marks).toEqual([
      {
        type: "comment",
        attrs: {
          id: "comment-1",
          userId: "user-1",
          draft: false,
          resolved: false,
        },
      },
    ]);
    expect(stateToProsemirror(updated.state!)).toEqual(updated.content);
  });

  it("anchors a comment to text", () => {
    const updated = anchorComment({ ...ids, state, anchorText: "brown fox" });
    expect(commentMarks({ content: updated.content })).toMatchObject([
      { id: "comment-1", userId: "user-1", text: "brown fox" },
    ]);
  });

  it("builds state when the document has none", () => {
    const updated = anchorComment({
      ...ids,
      content: documentContent,
      anchorText: "brown fox",
    });
    expect(updated.state).toBeTruthy();
    expect(commentMarks({ state: updated.state })).toMatchObject([
      { id: "comment-1", userId: "user-1", text: "brown fox" },
    ]);
  });

  it("errors when no node matches the anchorNodeId", () => {
    expect(() =>
      anchorComment({ ...ids, state, anchorNodeId: "unknown-hash" })
    ).toThrow("anchorNodeId was not found in the document");
  });

  it("errors when the anchor node is not in a document without state", () => {
    expect(() =>
      anchorComment({ ...ids, text: "", anchorNodeId: imageNodeId })
    ).toThrow("anchorNodeId was not found in the document");
  });

  it("errors when the anchor text is not in the document", () => {
    expect(() =>
      anchorComment({ ...ids, state, anchorText: "lazy dog" })
    ).toThrow(/anchorText was not found in the document/);
  });
});

describe("commentMarks", () => {
  it("returns the text each comment mark covers", () => {
    const mark = (id: string) => ({
      type: "comment",
      attrs: { id, userId: "user-1" },
    });
    const marks = commentMarks({
      content: paragraph(
        { type: "text", text: "anchor ", marks: [mark("a")] },
        { type: "text", text: "text", marks: [mark("a")] },
        { type: "text", text: " other", marks: [mark("b")] }
      ) as ProsemirrorData,
    });
    expect(SharedProsemirrorHelper.getAnchorTextForComment(marks, "a")).toEqual(
      "anchor text"
    );
    expect(
      SharedProsemirrorHelper.getAnchorTextForComment(marks, "c")
    ).toBeUndefined();
  });
});
