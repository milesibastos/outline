import { TextEditMode } from "@shared/types";
import {
  applyMarkdownUpdate,
  markdownToProsemirror,
  prosemirrorDiff,
  prosemirrorToHTML,
  prosemirrorToMarkdown,
  prosemirrorToPlainText,
  prosemirrorToState,
  restoreRevision,
  serializeProsemirror,
  stateToProsemirror,
} from "./content";

describe("content", () => {
  const content = markdownToProsemirror("Hello **world**\n\n- [ ] task");

  it("round-trips Markdown", () => {
    expect(prosemirrorToMarkdown(content)).toEqual(
      "Hello **world**\n\n- [ ] task"
    );
    expect(prosemirrorToMarkdown(content, { title: "Doc" })).toMatch(
      /^# Doc\n\nHello/
    );
  });

  it("serializes without normalizing", () => {
    const spaced = markdownToProsemirror("One\n\n\\\n\nTwo");
    expect(prosemirrorToMarkdown(spaced)).toEqual("One\n\n\nTwo");
    expect(serializeProsemirror(spaced)).toEqual("One\n\n\\\nTwo");
  });

  it("returns plain text", () => {
    expect(prosemirrorToPlainText(content)).toContain("Hello world");
  });

  it("builds state that holds the content", () => {
    const state = prosemirrorToState(content);
    expect(prosemirrorToMarkdown(stateToProsemirror(state))).toEqual(
      prosemirrorToMarkdown(content)
    );
    expect(prosemirrorToPlainText(stateToProsemirror(state))).toContain(
      "Hello world"
    );
  });

  it("renders HTML and diffs", async () => {
    const html = await prosemirrorToHTML(content, {
      includeStyles: false,
      includeHead: false,
    });
    expect(html).toContain("<strong>world</strong>");

    const after = markdownToProsemirror("Hello **there**");
    const diff = await prosemirrorDiff(content, after, {
      includeStyles: false,
      includeHead: false,
    });
    expect(diff).toContain("there");
  });

  it("applies Markdown to content and state", () => {
    const state = prosemirrorToState(content);
    const result = applyMarkdownUpdate({
      state,
      content,
      markdown: "Bye",
      editMode: TextEditMode.Append,
    });
    expect(result.text).toContain("Bye");
    expect(result.state).toBeDefined();
    expect(prosemirrorToPlainText(stateToProsemirror(result.state!))).toContain(
      "Bye"
    );

    // Documents without state are not given any.
    expect(
      applyMarkdownUpdate({ text: "Hi", markdown: "Hello" }).state
    ).toBeUndefined();
  });

  it("refuses a patch whose text is missing", () => {
    expect(() =>
      applyMarkdownUpdate({
        content,
        markdown: "x",
        editMode: TextEditMode.Patch,
        findText: "absent",
      })
    ).toThrow("The specified text was not found in the document");
  });

  // The revision cases of #documents.restore in
  // server/routes/api/documents/documents.test.ts.
  it("restores the collaborative state to a previous version", () => {
    const previous = markdownToProsemirror("original");
    const state = prosemirrorToState(markdownToProsemirror("updated"));

    const restored = restoreRevision({
      state,
      revision: { content: previous },
    });
    expect(restored.content).toEqual(previous);
    expect(restored.text).toEqual("original");
    expect(stateToProsemirror(restored.state ?? "")).toEqual(previous);
  });

  it("adds the trailing paragraph when restoring a revision", () => {
    const state = prosemirrorToState(markdownToProsemirror("updated"));
    const restored = restoreRevision({
      state,
      revision: { content: markdownToProsemirror("- item") },
    });
    expect(restored.content.content?.at(-1)?.type).toEqual("paragraph");
    const restoredState = stateToProsemirror(restored.state ?? "");
    expect(restoredState.content?.at(-1)?.type).toEqual("paragraph");
  });

  it("restores a revision of a document without state from its text", () => {
    const restored = restoreRevision({ revision: { text: "Old **text**" } });
    expect(restored.text).toEqual("Old **text**");
    expect(restored.state).toBeUndefined();
  });
});
