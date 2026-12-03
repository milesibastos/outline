import type { ProsemirrorData } from "@shared/types";
import { MentionType } from "@shared/types";
import env from "@server/env";
import { markdownToProsemirror } from "./content";
import { emailSnippet } from "./emails";

const paragraph = (...content: ProsemirrorData[]): ProsemirrorData => ({
  type: "paragraph",
  content,
});
const text = (value: string): ProsemirrorData => ({
  type: "text",
  text: value,
});
const doc = (...content: ProsemirrorData[]): ProsemirrorData => ({
  type: "doc",
  content,
});

const userId = "9a17c1c8-d178-4350-9001-203a73070fcb";
const mention = (id: string): ProsemirrorData => ({
  type: "mention",
  attrs: {
    id,
    type: MentionType.User,
    label: "test.user",
    modelId: userId,
    actorId: "ccec260a-e060-4925-ade8-17cfabaf2cac",
  },
});

describe("emailSnippet", () => {
  // The first render loads the editor and the CSS inliner's WebAssembly,
  // which can take longer than a test's timeout on a busy machine.
  beforeAll(async () => {
    await emailSnippet({
      kind: "content",
      content: markdownToProsemirror("Warm up"),
    });
  }, 60_000);

  it("renders the whole content with its CSS inlined", async () => {
    const html = await emailSnippet({
      kind: "content",
      content: markdownToProsemirror("A **bold** comment"),
    });
    expect(html).toContain("<strong");
    expect(html).toContain("bold</strong>");
    expect(html).toContain('style="');
    expect(html).not.toContain("<style");
  });

  it("inlines CSS without a URL, as the sidecar runs", async () => {
    const url = env.URL;
    env.URL = "";
    try {
      const html = await emailSnippet({
        kind: "content",
        content: markdownToProsemirror("A comment"),
        options: { baseUrl: "https://acme.example.com" },
      });
      expect(html).toContain("A comment");
    } finally {
      env.URL = url;
    }
  });

  // DocumentPublishedOrUpdatedEmail.test.ts
  it("previews the first three blocks", async () => {
    const html = await emailSnippet({
      kind: "leading",
      content: markdownToProsemirror(
        "First paragraph\n\nSecond paragraph\n\nThird paragraph\n\nFourth paragraph"
      ),
    });
    expect(html).toContain("First paragraph");
    expect(html).toContain("Third paragraph");
    expect(html).not.toContain("Fourth paragraph");
  });

  it("makes relative links absolute", async () => {
    const html = await emailSnippet({
      kind: "leading",
      content: markdownToProsemirror("See [another doc](/doc/another-abc123)"),
      options: { baseUrl: "https://example.outline.dev" },
    });
    expect(html).toContain("https://example.outline.dev/doc/another-abc123");
  });

  it("shows nothing for an empty document", async () => {
    const html = await emailSnippet({ kind: "leading", content: doc() });
    expect(html).toBeUndefined();
  });

  it("shows the block around the first new mention", async () => {
    const before = doc(paragraph(text("old "), mention("m1")));
    const content = doc(
      paragraph(text("old "), mention("m1")),
      paragraph(text("unrelated")),
      paragraph(text("new "), mention("m2"))
    );
    const html = await emailSnippet({
      kind: "mention",
      content,
      before,
      mention: { type: MentionType.User, modelId: userId },
    });
    expect(html).toContain("new ");
    expect(html).not.toContain("unrelated");
    expect(html).not.toContain("old ");
  });

  it("shows nothing when the mention is not new", async () => {
    const content = doc(paragraph(text("old "), mention("m1")));
    const html = await emailSnippet({
      kind: "mention",
      content,
      before: content,
      mention: { type: MentionType.User, modelId: userId },
    });
    expect(html).toBeUndefined();
  });

  it("only considers mentions of the given model", async () => {
    const html = await emailSnippet({
      kind: "mention",
      content: doc(paragraph(text("hi "), mention("m1"))),
      mention: { type: MentionType.User, modelId: "someone-else" },
    });
    expect(html).toBeUndefined();
  });

  it("renders a clipped diff", async () => {
    const lines = Array.from({ length: 8 }, (_, i) => `Paragraph ${i + 1}`);
    const before = markdownToProsemirror(lines.join("\n\n"));
    lines[6] = "Paragraph seven changed";
    const after = markdownToProsemirror(lines.join("\n\n"));

    const html = await emailSnippet({
      kind: "diff",
      content: after,
      before,
      options: { baseUrl: "https://example.outline.dev" },
    });
    expect(html).toContain("diff-insertion");
    expect(html).toContain("seven changed");
    expect(html).toContain("Paragraph 6");
    expect(html).not.toContain("Paragraph 2");
  });

  it("shows no diff without an earlier version or without changes", async () => {
    const content = markdownToProsemirror("Same");
    expect(await emailSnippet({ kind: "diff", content })).toBeUndefined();
    expect(
      await emailSnippet({ kind: "diff", content, before: content })
    ).toBeUndefined();
  });
});
