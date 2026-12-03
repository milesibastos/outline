import path from "node:path";
import fs from "fs-extra";
import { ZipFile } from "yazl";
import { DocumentValidation } from "@shared/validations";
import { convertDocument, convertImport, serializeImport } from "./content";

// These are the documentImporter tests (server/commands/documentImporter.test.ts)
// for its two halves, as the sidecar routes call them. The Go server copies images to
// attachments between them, so here images keep their sources.

const fixture = (fileName: string) =>
  fs.readFile(path.resolve(__dirname, "..", "test", "fixtures", fileName));

/**
 * Zips files, as buildZip in server/test/support does. That module loads the
 * database and the web service, which the sidecar's tests run without.
 */
function buildZip(files: Record<string, string | Buffer>): Promise<Buffer> {
  return new Promise((resolve, reject) => {
    const zip = new ZipFile();
    const chunks: Buffer[] = [];

    zip.outputStream.on("data", (chunk: Buffer) => chunks.push(chunk));
    zip.outputStream.on("end", () => resolve(Buffer.concat(chunks)));
    zip.outputStream.on("error", reject);

    for (const [name, contents] of Object.entries(files)) {
      zip.addBuffer(
        Buffer.isBuffer(contents) ? contents : Buffer.from(contents, "utf8"),
        name
      );
    }
    zip.end();
  });
}

/** documentImporter without the image copy. */
async function importFile(
  fileName: string,
  mimeType: string,
  content: Buffer | string
) {
  const converted = await convertImport(
    Buffer.from(content),
    fileName,
    mimeType
  );
  const { text, state } = serializeImport(converted.content, converted.title);
  return { ...converted, text, state };
}

const docx =
  "application/vnd.openxmlformats-officedocument.wordprocessingml.document";

describe("import", () => {
  it("should convert Word Document to markdown", async () => {
    const response = await importFile(
      "images.docx",
      docx,
      await fixture("images.docx")
    );
    expect(response.text).toContain("This is a test document for images");
    expect(response.text).toContain("![](data:image/");
    expect(response.title).toEqual("images");
  });

  it("should convert a TextPack bundle to markdown", async () => {
    const content = await buildZip({
      "Note.textbundle/info.json": JSON.stringify({
        version: 2,
        type: "net.daringfireball.markdown",
      }),
      "Note.textbundle/text.markdown":
        "# My Note\n\nHello world!\n\n![a photo](assets/image.png)\n",
      "Note.textbundle/assets/image.png": Buffer.from(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==",
        "base64"
      ),
    });
    const response = await importFile(
      "My Note.textpack",
      "application/octet-stream",
      content
    );
    expect(response.text).toContain("Hello world!");
    expect(response.text).toContain("![a photo](data:image/png;base64,");
    expect(response.title).toEqual("My Note");
  });

  it("should keep a file embedded in HTML for the image copy", async () => {
    const html = `<h1>Notes</h1><p><a href="data:application/pdf;base64,JVBERi0xLjQK">the spec</a></p>`;
    const response = await importFile("notes.html", "text/html", html);
    expect(response.text).toContain(
      "[the spec](data:application/pdf;base64,JVBERi0xLjQK)"
    );
  });

  it("should not strip content after period in title", async () => {
    const response = await importFile(
      "01. test",
      docx,
      await fixture("images.docx")
    );
    expect(response.text).toContain("This is a test document for images");
    expect(response.title).toEqual("01. test");
  });

  it("should convert Word Document to markdown for application/octet-stream mimetype", async () => {
    const response = await importFile(
      "images.docx",
      "application/octet-stream",
      await fixture("images.docx")
    );
    expect(response.text).toContain("This is a test document for images");
    expect(response.title).toEqual("images");
  });

  it("should error when a file with application/octet-stream mimetype has an unsupported extension", async () => {
    await expect(
      importFile(
        "corrupt.zip",
        "application/octet-stream",
        await fixture("corrupt.zip")
      )
    ).rejects.toThrow("File type application/octet-stream not supported");
  });

  it("should convert HTML Document to markdown", async () => {
    const response = await importFile(
      "webpage.html",
      "text/html",
      await fixture("webpage.html")
    );
    expect(response.text).toContain("Text paragraph");
    expect(response.title).toEqual("Heading 1");
  });

  it("should convert Confluence Word output to markdown", async () => {
    const response = await importFile(
      "confluence.doc",
      "application/msword",
      await fixture("confluence.doc")
    );
    expect(response.text).toContain("this is a test document");
    expect(response.title).toEqual("Heading 1");
  });

  it("should convert MHTML Document to markdown", async () => {
    const response = await importFile(
      "webpage.mhtml",
      "multipart/related",
      await fixture("webpage.mhtml")
    );
    expect(response.text).toContain("Text paragraph with a logo below");
    expect(response.title).toEqual("Heading 1");
  });

  it("should convert an .eml Document to markdown, using the Subject as the title", async () => {
    const response = await importFile(
      "email-with-image.eml",
      "message/rfc822",
      await fixture("email-with-image.eml")
    );
    expect(response.text).toContain("Text paragraph with our logo");
    expect(response.title).toEqual("Meeting notes");
  });

  it("should load markdown", async () => {
    const response = await importFile(
      "markdown.md",
      "text/plain",
      await fixture("markdown.md")
    );
    expect(response.text).toContain("This is a test paragraph");
    expect(response.title).toEqual("Heading 1");
  });

  it("should handle only title", async () => {
    const response = await importFile("markdown.md", "text/plain", "# Title");
    expect(response.text).toEqual("");
    expect(response.title).toEqual("Title");
  });

  it("should remove frontmatter from the body", async () => {
    const response = await importFile(
      "markdown-frontmatter.md",
      "text/plain",
      await fixture("markdown-frontmatter.md")
    );
    expect(response.text).not.toContain("```yaml");
    expect(response.text).not.toContain("title: Test Document");
    expect(response.text).not.toContain("author: John Doe");
    expect(response.text).toContain("This is content after frontmatter");

    // Frontmatter title is authoritative, the heading stays in the body
    expect(response.title).toEqual("Test Document");
    expect(response.text).toContain("# Heading 1");
  });

  it("should fallback to extension if mimetype unknown", async () => {
    const response = await importFile(
      "markdown.md",
      "application/lol",
      await fixture("markdown.md")
    );
    expect(response.text).toContain("This is a test paragraph");
    expect(response.title).toEqual("Heading 1");
  });

  it("should error with unknown file type", async () => {
    await expect(
      importFile("empty.zip", "executable/zip", await fixture("empty.zip"))
    ).rejects.toThrow("File type executable/zip not supported");
  });

  it("should preserve dollar signs in HTML input", async () => {
    const content = `
      <!DOCTYPE html>
      <html>
          <head>
              <title>Test</title>
          </head>
          <body>
            <p>$100</p>
          </body>
      </html>
    `;
    const response = await importFile("test.html", "text/html", content);
    expect(response.text).toEqual("$100");
  });

  it("should not escape dollar signs in inline code in HTML input", async () => {
    const content = `
      <!DOCTYPE html>
      <html>
          <head>
              <title>Test</title>
          </head>
          <body>
            <code>echo $foo</code>
          </body>
      </html>
    `;
    const response = await importFile("test.html", "text/html", content);
    expect(response.text).toEqual("`echo $foo`");
  });

  it("should not escape dollar signs in code blocks in HTML input", async () => {
    // Using .code-block class which the schema recognizes for code blocks
    const content = `
      <!DOCTYPE html>
      <html>
          <head>
              <title>Test</title>
          </head>
          <body>
            <div class="code-block" data-language="javascript"><pre><code>echo $foo
echo $bar</code></pre></div>
          </body>
      </html>
    `;
    const response = await importFile("test.html", "text/html", content);
    expect(response.text).toEqual("```javascript\necho $foo\necho $bar\n```");
  });

  it("should take the title from the file name without its extensions", async () => {
    const response = await importFile("notes.txt", "text/plain", "Hello");
    expect(response.title).toEqual("notes");
    expect(response.text).toEqual("Hello");
  });

  it("should truncate long titles", async () => {
    const response = await importFile(
      "notes.md",
      "text/markdown",
      `# ${"a".repeat(200)}`
    );
    expect(response.title).toHaveLength(DocumentValidation.maxTitleLength);
    expect(response.title.endsWith("...")).toBe(true);
  });

  it("should build state that holds the content", async () => {
    const response = await importFile("notes.md", "text/markdown", "Hello");
    expect(Buffer.from(response.state, "base64").length).toBeGreaterThan(0);
  });

  it("should refuse a document whose state is too large", () => {
    const paragraph = {
      type: "paragraph",
      content: [{ type: "text", text: "x".repeat(1024) }],
    };
    const content = {
      type: "doc",
      content: Array.from(
        { length: DocumentValidation.maxStateLength / 1024 + 1 },
        () => paragraph
      ),
    };
    expect(() => serializeImport(content, "Big")).toThrow(
      'The document "Big" is too large to import, please reduce the length and try again'
    );
  });
});

describe("convertDocument", () => {
  const markdown = (text: string, extractTitle = true, transform?: string) =>
    convertDocument(Buffer.from(text), "Page.md", "text/markdown", {
      extractTitle,
      transform,
    });

  it("lifts a leading heading out as the title", async () => {
    const response = await markdown("# Parent\n\nParent body");
    expect(response.title).toBe("Parent");
    expect(JSON.stringify(response.content)).not.toContain('"heading"');
    expect(JSON.stringify(response.content)).toContain("Parent body");
  });

  it("keeps the heading in the body without extractTitle", async () => {
    const response = await markdown("# Parent\n\nParent body", false);
    expect(response.title).toBe("");
    expect(JSON.stringify(response.content)).toContain('"heading"');
  });

  it("has no title for a file without a heading", async () => {
    const response = await markdown("Just text");
    expect(response.title).toBe("");
  });

  it("parses mention markdown as a document mention", async () => {
    const response = await markdown(
      "[up](x) @[Parent](mention://5d7f0e3c-6a6b-4c0f-9a43-2c1d2f8b1e11/document/9b4a51d2-8a4e-4e65-8a3c-0c6f86f0d0a1)"
    );
    const json = JSON.stringify(response.content);
    expect(json).toContain('"type":"mention"');
    expect(json).toContain("9b4a51d2-8a4e-4e65-8a3c-0c6f86f0d0a1");
  });

  it("applies the Slab transform to file links", async () => {
    const file =
      "https://slabstatic.com/prod/uploads/8807b6f8/posts/files/AbC123.pdf?jwt=signed";
    const response = await markdown(
      `Intro\n\n[Quarterly report.pdf](${file})`,
      false,
      "slab"
    );
    expect(response.content.content?.[1]).toMatchObject({
      type: "attachment",
      attrs: { href: file, title: "Quarterly report.pdf" },
    });
  });
});
