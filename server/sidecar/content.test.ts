import { TextEditMode } from "@shared/types";
import {
  applyMarkdownUpdate,
  markdownToProsemirror,
  prosemirrorDiff,
  prosemirrorToHTML,
  prosemirrorToMarkdown,
  prosemirrorToPlainText,
  prosemirrorToState,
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

  it("returns the serializer's output unnormalized when raw", () => {
    const spaced = markdownToProsemirror("One\n\n\\\n\nTwo");
    expect(prosemirrorToMarkdown(spaced)).toEqual("One\n\n\nTwo");
    expect(prosemirrorToMarkdown(spaced, { raw: true })).toEqual(
      "One\n\n\\\nTwo"
    );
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
});
