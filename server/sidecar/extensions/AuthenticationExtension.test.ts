import type { Hocuspocus, onAuthenticatePayload } from "@hocuspocus/server";
import {
  AuthorizationChanged,
  DocumentReset,
  EditorUpdateError,
} from "@shared/collaboration/CloseEvents";
import type { Authentication, Backend } from "../Backend";
import { BackendError } from "../Backend";
import { AuthenticationExtension } from "./AuthenticationExtension";

const auth: Authentication = {
  user: { id: "user", name: "Ada", teamId: "team" },
  documentId: "doc",
  collectionId: "coll",
  stateGeneration: 0,
  readOnly: false,
  expiresAt: "2030-01-01T00:00:00Z",
};

function payload(documentName: string, editorVersion = "17.1.0") {
  return {
    connection: { readOnly: false },
    token: "token",
    documentName,
    requestHeaders: { host: "outline.test:3000" },
    requestParameters: new URLSearchParams({ editorVersion }),
  } as unknown as onAuthenticatePayload;
}

describe("AuthenticationExtension", () => {
  it("authenticates through the backend", async () => {
    const authenticate = vi.fn(async () => ({ ...auth, readOnly: true }));
    const extension = new AuthenticationExtension({
      authenticate,
    } as unknown as Backend);
    const data = payload("document.doc");

    const context = await extension.onAuthenticate(data);
    expect(authenticate).toHaveBeenCalledWith("token", "doc", "outline.test");
    expect(context.user?.id).toEqual("user");
    expect(context.expiresAt).toEqual(new Date("2030-01-01T00:00:00Z"));
    expect(data.connection.readOnly).toBe(true);
  });

  it("sends clients of another generation to the current one", async () => {
    const extension = new AuthenticationExtension({
      authenticate: async () => ({ ...auth, stateGeneration: 2 }),
    } as unknown as Backend);

    await expect(
      extension.onAuthenticate(payload("document.doc.1"))
    ).rejects.toBe(DocumentReset);
    await expect(
      extension.onAuthenticate(payload("document.doc", "16.0.0"))
    ).rejects.toBe(EditorUpdateError);
  });

  it("refuses other spellings of the id and refused tokens", async () => {
    const extension = new AuthenticationExtension({
      authenticate: async () => auth,
    } as unknown as Backend);
    await expect(
      extension.onAuthenticate(payload("document.my-doc-abc"))
    ).rejects.toThrow("Invalid document name");

    const refusing = new AuthenticationExtension({
      authenticate: async () => {
        throw new BackendError(403, "authorization_required", "Nope");
      },
    } as unknown as Backend);
    await expect(
      refusing.onAuthenticate(payload("document.doc"))
    ).rejects.toThrow("Nope");
  });

  it("closes connections within an access change", async () => {
    const connection = (context: object) => ({ context, close: vi.fn() });
    const ada = connection({ user: { id: "ada" }, collectionId: "a" });
    const bob = connection({ user: { id: "bob" }, collectionId: "b" });
    const other = connection({ user: { id: "ada" }, collectionId: "a" });
    const instance = {
      documents: new Map([
        ["document.one", { getConnections: () => [ada, bob] }],
        ["document.two", { getConnections: () => [other] }],
      ]),
    } as unknown as Hocuspocus;

    const extension = new AuthenticationExtension({} as Backend);
    await extension.onConfigure({ instance } as never);

    expect(
      extension.disconnect({ userIds: ["ada"], documentIds: ["one"] })
    ).toBe(1);
    expect(ada.close).toHaveBeenCalledWith(AuthorizationChanged);
    expect(extension.disconnect({ collectionId: "b" })).toBe(1);
    expect(bob.close).toHaveBeenCalled();
    expect(() => extension.disconnect({})).toThrow();
    await extension.onDestroy({} as never);
  });
});
