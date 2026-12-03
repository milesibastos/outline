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

  describe("disconnect", () => {
    const connection = (userId: string) => ({
      context: { user: { id: userId } },
      close: vi.fn(),
    });

    /**
     * An extension whose Go server says that ada is a member of the group
     * and that document one is in collection a.
     */
    const configure = async (connections: Record<string, object[]>) => {
      const scope = vi.fn(
        async (request: {
          groupId?: string;
          userIds: string[];
          collectionId?: string;
          documentIds: string[];
        }) => ({
          userIds: request.groupId
            ? request.userIds.filter((id) => id === "ada")
            : request.userIds,
          documentIds: request.collectionId
            ? request.documentIds.filter(
                (id) => request.collectionId === "a" && id === "one"
              )
            : request.documentIds,
        })
      );
      const instance = {
        documents: new Map(
          Object.entries(connections).map(([documentId, forDocument]) => [
            `document.${documentId}`,
            { getConnections: () => forDocument },
          ])
        ),
      } as unknown as Hocuspocus;
      const extension = new AuthenticationExtension({
        scope,
      } as unknown as Backend);
      await extension.onConfigure({ instance } as never);
      return { extension, scope };
    };

    it("should disconnect connections for documents in the collection", async () => {
      const ada = connection("ada");
      const { extension } = await configure({ one: [ada] });
      await extension.disconnect({ userIds: ["ada"], collectionId: "a" });
      expect(ada.close).toHaveBeenCalledWith(AuthorizationChanged);
      await extension.onDestroy({} as never);
    });

    it("should disconnect connections for members of the group", async () => {
      const ada = connection("ada");
      const { extension, scope } = await configure({ one: [ada] });
      await extension.disconnect({ groupId: "group" });
      expect(ada.close).toHaveBeenCalledWith(AuthorizationChanged);
      expect(scope).toHaveBeenCalledWith({
        groupId: "group",
        userIds: ["ada"],
        collectionId: undefined,
        documentIds: ["one"],
      });
      await extension.onDestroy({} as never);
    });

    it("should not disconnect connections belonging to another user", async () => {
      const ada = connection("ada");
      const { extension } = await configure({ one: [ada] });
      await extension.disconnect({ userIds: ["bob"], collectionId: "a" });
      expect(ada.close).not.toHaveBeenCalled();
      await extension.onDestroy({} as never);
    });

    it("should not disconnect connections for documents in another collection", async () => {
      const ada = connection("ada");
      const { extension } = await configure({ one: [ada] });
      await extension.disconnect({ collectionId: "b" });
      expect(ada.close).not.toHaveBeenCalled();
      await extension.onDestroy({} as never);
    });

    it("should not disconnect connections for users outside the group", async () => {
      const bob = connection("bob");
      const { extension } = await configure({ one: [bob] });
      await extension.disconnect({ groupId: "group" });
      expect(bob.close).not.toHaveBeenCalled();
      await extension.onDestroy({} as never);
    });

    it("should not disconnect connections for other documents", async () => {
      const ada = connection("ada");
      const { extension, scope } = await configure({ one: [ada] });
      await extension.disconnect({ documentIds: ["other-document-id"] });
      expect(ada.close).not.toHaveBeenCalled();
      expect(scope).not.toHaveBeenCalled();
      await extension.onDestroy({} as never);
    });

    it("closes connections within an access change", async () => {
      const ada = connection("ada");
      const bob = connection("bob");
      const other = connection("ada");
      const { extension, scope } = await configure({
        one: [ada, bob],
        two: [other],
      });

      await extension.disconnect({ userIds: ["ada"], documentIds: ["one"] });
      expect(ada.close).toHaveBeenCalledWith(AuthorizationChanged);
      expect(other.close).not.toHaveBeenCalled();
      expect(bob.close).not.toHaveBeenCalled();
      expect(scope).not.toHaveBeenCalled();
      await extension.onDestroy({} as never);
    });
  });
});
