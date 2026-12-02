import type {
  onLoadDocumentPayload,
  onStoreDocumentPayload,
} from "@hocuspocus/server";
import * as Y from "yjs";
import { ProsemirrorHelper } from "@server/models/helpers/ProsemirrorHelper";
import type { Backend, StoreRequest, StoredDocument } from "../Backend";
import { PersistenceExtension } from "./PersistenceExtension";

const paragraph = (text: string) => ({
  type: "doc",
  content: [{ type: "paragraph", content: [{ type: "text", text }] }],
});

function roomWith(text: string) {
  const document = new Y.Doc();
  Y.applyUpdate(
    document,
    ProsemirrorHelper.toState(ProsemirrorHelper.toYDoc(paragraph(text)))
  );
  return document;
}

function textOf(ydoc: Y.Doc) {
  return ProsemirrorHelper.toMarkdown(ProsemirrorHelper.fromYDoc(ydoc));
}

describe("PersistenceExtension", () => {
  it("builds the first state again when the content changed meanwhile", async () => {
    const stored: StoredDocument[] = [
      { state: "", stateGeneration: 0, content: paragraph("Old"), source: "a" },
      { state: "", stateGeneration: 0, content: paragraph("New"), source: "b" },
    ];
    const initialize = vi.fn(
      async (
        _id: string,
        generation: number,
        _state: string,
        source?: string
      ) =>
        source === "b"
          ? { initialized: true, stateGeneration: generation }
          : { initialized: false, state: "", stateGeneration: generation }
    );
    const extension = new PersistenceExtension({
      load: vi.fn(async () => stored.shift()),
      initialize,
    } as unknown as Backend);

    // Hocuspocus rooms are Y.Docs that can tell whether a field is empty.
    const document = Object.assign(new Y.Doc(), {
      isEmpty: (field: string) => document.getXmlFragment(field).length === 0,
    });
    await extension.onLoadDocument({
      documentName: "document.doc",
      document,
    } as unknown as onLoadDocumentPayload);

    expect(initialize).toHaveBeenCalledTimes(2);
    expect(textOf(document)).toEqual("New");
  });

  it("does not attribute saves to permanent users", async () => {
    let request: StoreRequest | undefined;
    const extension = new PersistenceExtension({
      store: vi.fn(async (r: StoreRequest) => {
        request = r;
        return { reset: false };
      }),
    } as unknown as Backend);

    const document = roomWith("Hi");
    await extension.afterLoadDocument({
      documentName: "document.doc",
      document,
    } as never);

    // Written by a client, with no connection recorded as its origin.
    document.getMap("users").set("someone", new Y.Map());

    await extension.onStoreDocument({
      document,
      documentName: "document.doc",
      clientsCount: 0,
      context: {},
      requestParameters: new URLSearchParams(),
    } as unknown as onStoreDocumentPayload);

    expect(request?.collaboratorIds).toEqual([]);
    expect(request?.permanentUserIds).toEqual(["someone"]);
  });

  it("waits for saves in progress when flushed", async () => {
    let finish = () => {};
    const extension = new PersistenceExtension({
      store: vi.fn(
        () =>
          new Promise((resolve) => {
            finish = () => resolve({ reset: false });
          })
      ),
    } as unknown as Backend);

    const document = roomWith("Hi");
    await extension.afterLoadDocument({
      documentName: "document.doc",
      document,
    } as never);
    document.getText("t").insert(0, "x");

    void extension.onStoreDocument({
      document,
      documentName: "document.doc",
      clientsCount: 0,
      context: {},
      requestParameters: new URLSearchParams(),
    } as unknown as onStoreDocumentPayload);

    let flushed = false;
    const flush = extension.flush().then(() => {
      flushed = true;
    });
    await new Promise((resolve) => setImmediate(resolve));
    expect(flushed).toBe(false);

    finish();
    await flush;
    expect(flushed).toBe(true);
  });
});
