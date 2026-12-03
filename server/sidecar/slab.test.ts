import * as original from "plugins/slab/server/tasks/SlabAPIImportTask";
import { parser } from "@server/editor";
import { convertSlabFileLinks, isSlabFileUrl } from "./slab";

// The sidecar's copy of the Slab transform must give what the plugin's does.
// The cases are those of SlabAPIImportTask.test.ts.

const signedFileUrl =
  "https://slabstatic.com/prod/uploads/8807b6f8/posts/files/AbC123.pdf?jwt=eyJhbGciOiJSUzI1NiJ9.signed";

describe("Slab transform copy", () => {
  it.each([
    `Intro\n\n[Quarterly report.pdf](${signedFileUrl})\n\nOutro`,
    `See the [report](${signedFileUrl}) for details.`,
    `[Org chart](${signedFileUrl})`,
    `[**Quarterly** report](${signedFileUrl})`,
    `## Download [Report](${signedFileUrl})`,
    `[${signedFileUrl}](${signedFileUrl})`,
    `- [Sheet.xlsx](${signedFileUrl})\n- plain item`,
    `[Site](https://example.com) and [Post](https://walkers.slab.com/posts/foo-abc12345)\n\n![](https://slabstatic.com/prod/uploads/x/posts/images/a.png)`,
  ])("converts %s as the plugin does", (markdown) => {
    const doc = parser.parse(markdown);
    if (!doc) {
      throw new Error(`The markdown did not parse: ${markdown}`);
    }
    expect(convertSlabFileLinks(doc).toJSON()).toEqual(
      original.convertSlabFileLinks(doc).toJSON()
    );
  });

  it.each([
    signedFileUrl,
    "https://static.slab.com/prod/uploads/8807b6f8/posts/images/a.jpeg",
    "https://walkers.slab.com/files/report.pdf?jwt=abc",
    "https://walkers.slab.com/posts/foo-abc12345",
    "https://example.com/report.pdf",
    "./attachments/report.pdf",
  ])("detects %s as the plugin does", (href) => {
    expect(isSlabFileUrl(href)).toBe(original.isSlabFileUrl(href));
  });
});
