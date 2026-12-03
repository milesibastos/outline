import type { AddressInfo } from "node:net";
import http from "node:http";
import notionPage from "@server/test/fixtures/notion-page.json";
import { Api } from "./Api";
import type { AuthenticationExtension } from "./extensions/AuthenticationExtension";
import type { APIUpdateExtension } from "./extensions/APIUpdateExtension";
import { inProcess } from "./tasks";

describe("Api", () => {
  const disconnect = vi.fn(() => 0);
  const reload = vi.fn(async () => 1);
  let server: http.Server;
  let url: string;

  beforeAll(async () => {
    const api = new Api(
      "secret",
      { disconnect } as unknown as AuthenticationExtension,
      { reload } as unknown as APIUpdateExtension,
      inProcess
    );
    server = http.createServer((req, res) => void api.handle(req, res));
    await new Promise<void>((resolve) => server.listen(0, resolve));
    url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
  });

  afterAll(() => server.close());

  const post = async (route: string, body: unknown, secret = "secret") => {
    const res = await fetch(`${url}/${route}`, {
      method: "POST",
      headers: { Authorization: `Bearer ${secret}` },
      body: JSON.stringify(body),
    });
    return { status: res.status, body: await res.json() };
  };

  it("requires the secret", async () => {
    const res = await post("markdown.toProsemirror", { markdown: "x" }, "no");
    expect(res.status).toEqual(401);
    expect(res.body.error).toEqual("authentication_required");
  });

  it("converts Markdown", async () => {
    const res = await post("markdown.toProsemirror", { markdown: "Hi" });
    expect(res.status).toEqual(200);
    expect(res.body.content.type).toEqual("doc");

    const md = await post("prosemirror.toMarkdown", {
      content: res.body.content,
    });
    expect(md.body).toEqual({ markdown: "Hi" });
  });

  it("validates input", async () => {
    expect((await post("prosemirror.toMarkdown", { content: 1 })).status).toBe(
      400
    );
    expect((await post("collaboration.disconnect", {})).status).toBe(400);
    expect(
      (await post("documents.applyUpdate", { markdown: "x", editMode: "x" }))
        .status
    ).toBe(400);
    expect((await post("nope", {})).status).toBe(404);
  });

  it("converts Notion blocks", async () => {
    const res = await post("notion.toProsemirror", { blocks: notionPage });
    expect(res.status).toEqual(200);
    expect(res.body.content.type).toEqual("doc");
    expect(res.body.content.content.length).toBeGreaterThan(0);

    // The result is a document of the editor's schema.
    const md = await post("prosemirror.toMarkdown", {
      content: res.body.content,
    });
    expect(md.status).toEqual(200);
    expect(md.body.markdown).toContain("Bulleted list item");

    expect((await post("notion.toProsemirror", {})).status).toBe(400);
    expect((await post("notion.toProsemirror", { blocks: [1] })).status).toBe(
      400
    );
  });

  it("serves the comment routes", async () => {
    const prepared = await post("comments.prepare", { text: "Hi **there**" });
    expect(prepared.status).toEqual(200);
    expect(prepared.body.data.type).toEqual("doc");

    const invalid = await post("comments.prepare", { data: null });
    expect(invalid.status).toEqual(400);
    expect(invalid.body).toEqual({
      error: "validation_error",
      message: "data: Invalid data",
    });

    const anchored = await post("comments.anchor", {
      text: "Hello world",
      commentId: "c1",
      userId: "u1",
      anchorText: "world",
    });
    expect(anchored.status).toEqual(200);
    expect(anchored.body.state).toBeTruthy();

    const marks = await post("documents.commentMarks", {
      state: anchored.body.state,
    });
    expect(marks.body.marks).toMatchObject([{ id: "c1", text: "world" }]);
  });

  // The first snippet loads JSDOM and the CSS inliner's WebAssembly, which
  // can take longer than the default timeout on a busy machine.
  it("serves email snippets", async () => {
    const { body } = await post("markdown.toProsemirror", { markdown: "Hi" });
    const snippet = await post("emails.snippet", {
      kind: "content",
      content: body.content,
    });
    expect(snippet.status).toEqual(200);
    expect(snippet.body.html).toContain("Hi");

    const unchanged = await post("emails.snippet", {
      kind: "diff",
      content: body.content,
      before: body.content,
    });
    expect(unchanged.body).toEqual({ html: null });

    const invalid = await post("emails.snippet", {
      kind: "nope",
      content: body.content,
    });
    expect(invalid.status).toEqual(400);

    const invalidMention = await post("emails.snippet", {
      kind: "mention",
      content: body.content,
      mention: { type: "nope" },
    });
    expect(invalidMention.status).toEqual(400);
  }, 60_000);

  it("applies an empty editMode as replace", async () => {
    const res = await post("documents.applyUpdate", {
      text: "Old",
      markdown: "New",
      editMode: "",
    });
    expect(res.status).toEqual(200);
    expect(res.body.text).toEqual("New");
  });

  it("answers patch errors as validation errors", async () => {
    const res = await post("documents.applyUpdate", {
      text: "Hello",
      markdown: "x",
      editMode: "patch",
      findText: "absent",
    });
    expect(res).toEqual({
      status: 400,
      body: {
        error: "validation_error",
        message: "The specified text was not found in the document",
      },
    });
  });

  it("restores a revision", async () => {
    const res = await post("documents.restoreRevision", {
      revision: { text: "Old" },
    });
    expect(res.status).toEqual(200);
    expect(res.body.text).toEqual("Old");
    expect(
      (await post("documents.restoreRevision", { revision: "x" })).status
    ).toBe(400);
  });

  it("applies a template", async () => {
    const res = await post("documents.applyTemplate", {
      template: { text: "By {author}" },
      title: "Notes",
      user: { name: "Ana", language: "en_US" },
    });
    expect(res.status).toEqual(200);
    expect(res.body.title).toEqual("Notes");
    expect(res.body.text).toEqual("By Ana");
    expect(
      (await post("documents.applyTemplate", { template: {}, title: "x" }))
        .status
    ).toBe(400);
  });

  it("detects the language of content", async () => {
    const markdown = (await post("markdown.toProsemirror", { markdown: "x" }))
      .body.content;
    expect(
      await post("prosemirror.detectLanguage", { content: markdown })
    ).toEqual({ status: 200, body: { language: null } });
    expect(
      (await post("prosemirror.detectLanguage", { content: "x" })).status
    ).toBe(400);
  });

  it("imports a file in two steps", async () => {
    const converted = await post("documents.convertImport", {
      data: Buffer.from("# Notes\n\nHello").toString("base64"),
      fileName: "notes.md",
      mimeType: "text/markdown",
    });
    expect(converted.status).toEqual(200);
    expect(converted.body.title).toEqual("Notes");

    const serialized = await post("documents.serializeImport", {
      content: converted.body.content,
      title: converted.body.title,
    });
    expect(serialized.status).toEqual(200);
    expect(serialized.body.text).toEqual("Hello");
    expect(serialized.body.state).toEqual(expect.any(String));
  });

  it("converts a page with an importer's transform", async () => {
    const file = "https://slabstatic.com/prod/uploads/x/posts/files/AbC123.pdf";
    const page = {
      data: Buffer.from(`# Page\n\n[Report](${file})`).toString("base64"),
      fileName: "Page.md",
      mimeType: "text/markdown",
      extractTitle: false,
    };
    const converted = await post("documents.convert", {
      ...page,
      transform: "slab",
    });
    expect(converted.status).toEqual(200);
    expect(converted.body.title).toEqual("");
    expect(
      converted.body.content.content.map((n: { type: string }) => n.type)
    ).toEqual(["heading", "attachment"]);

    expect(
      (await post("documents.convert", { ...page, transform: "notion" })).status
    ).toBe(400);
  });

  it("answers unsupported files as import errors", async () => {
    const res = await post("documents.convertImport", {
      data: "",
      fileName: "file.exe",
      mimeType: "executable/zip",
    });
    expect(res).toEqual({
      status: 400,
      body: {
        error: "import_error",
        message: "File type executable/zip not supported",
      },
    });
  });

  it("passes notifications to the extensions", async () => {
    await post("collaboration.reload", { documentId: "doc" });
    expect(reload).toHaveBeenCalledWith("doc");

    await post("collaboration.disconnect", { userIds: ["user"] });
    expect(disconnect).toHaveBeenCalledWith({
      userIds: ["user"],
      groupId: undefined,
      collectionId: undefined,
      documentIds: undefined,
    });

    await post("collaboration.disconnect", {
      groupId: "group",
      collectionId: "collection",
    });
    expect(disconnect).toHaveBeenLastCalledWith({
      userIds: undefined,
      groupId: "group",
      collectionId: "collection",
      documentIds: undefined,
    });
  });
});
