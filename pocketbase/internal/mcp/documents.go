package mcp

import (
	"net/http"
	"slices"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// This file ports server/mcp/tools/documents.ts.

func documentTools(c *call) []*Tool {
	personal := `"` + documents.PersonalCollectionID + `"`
	ownerIDs := Field{Name: "ownerIds", Kind: StringArray, Optional: true, Format: "uuid", MaxLength: collections.MaxOwners}
	var tools []*Tool
	if c.can("documents.list") {
		tools = append(tools, &Tool{
			Name:        "list_documents",
			Title:       "Search documents",
			Description: "Searches documents the user has access to. Performs full-text search across document content when a query is provided, or lists recent documents when no query is given. Archived documents are excluded unless includeArchived is set. Optionally filter by collection. To retrieve the full contents or hierarchy of a specific collection, use list_collection_documents instead.",
			Annotations: ReadOnly,
			Input: append(Schema{
				{Name: "query", Kind: String, Optional: true, EmptyAsMissing: true, Description: "A search query to find documents by content or title. When omitted, returns recent documents."},
				{Name: "collectionId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "A collection ID to filter documents by."},
				{Name: "ownerId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "A user ID to filter documents by, only documents owned by this user are returned."},
				{Name: "includeArchived", Kind: Boolean, Optional: true, Description: "Whether to include archived documents in the results. Defaults to false, as archived documents are usually outdated."},
			}, pagination...),
			Run: c.listDocuments,
		})
	}
	if c.can("collections.documents") {
		tools = append(tools, &Tool{
			Name:        "list_collection_documents",
			Title:       "List all documents in a collection",
			Description: "Returns the complete hierarchical tree of published documents in a collection, including nested sub-documents. Use this to enumerate every document in a collection or to understand parent/child relationships. Drafts and archived documents are not included.",
			Annotations: ReadOnly,
			Input: Schema{
				{Name: "collectionId", Kind: String, Description: "The ID of the collection whose document tree to return."},
			},
			Run: c.listCollectionDocuments,
		})
	}
	if c.can("documents.create") {
		owners := ownerIDs
		owners.Description = "The IDs of users responsible for the document. Owners must be members or admins of the workspace, use list_users to find user IDs."
		tools = append(tools, &Tool{
			Name:        "create_document",
			Title:       "Create document",
			Description: `Creates a new document from markdown or HTML content. Requires a collectionId to place the document in a collection, or parentDocumentId to nest it under an existing document. Use the collectionId ` + personal + ` to place the document in the user's personal collection, which only they can see and which is created if it does not exist yet. Pass a templateId (from list_templates) to pre-fill the document from a template; the template's content is used unless text is also provided.`,

			// HTML imports download remote images and videos.
			Annotations: Annotations{OpenWorldHint: true},
			Input: Schema{
				{Name: "title", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The title of the document. Defaults to the template's title when a templateId is provided."},
				{Name: "text", Kind: String, Optional: true, Description: `The content of the document. Interpreted as markdown unless format is set to "html".`},
				{Name: "format", Kind: String, Optional: true, Enum: []string{"markdown", "html"}, Description: `The format of the text content. Defaults to "markdown"; use "html" for rich HTML input.`},
				{Name: "sourceFileName", Kind: String, Optional: true, EmptyAsMissing: true, Description: `The name of the file the content was read from, e.g. "notes.md". Recorded on the document and shown to users as the file it was imported from, so only set it when the content genuinely came from a file. Also used as the title when the content has no heading and no title is given.`},
				{Name: "collectionId", Kind: String, Optional: true, EmptyAsMissing: true, Description: `The collection to place the document in, or ` + personal + ` for the user's personal collection.`},
				{Name: "parentDocumentId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The parent document ID to nest this document under."},
				{Name: "templateId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The ID of a template to pre-fill the new document from. The template's title, content, icon, and color are used unless overridden by the corresponding parameters."},
				{Name: "icon", Kind: String, Optional: true, EmptyAsMissing: true, Description: "An icon for the document. " + iconDescription},
				{Name: "color", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The hex color for the document icon, e.g. #FF0000."},
				{Name: "publish", Kind: Boolean, Optional: true, Description: "Whether to publish the document. Defaults to true. Set to false to create as a draft."},
				{Name: "fullWidth", Kind: Boolean, Optional: true, Description: "Whether the document should occupy full width of the screen. Defaults to false. Do not set this to true for HTML input unless the user explicitly asks for a full-width document layout."},
				owners,
			},
			Run: c.createDocument,
		})
	}
	if c.can("documents.move") {
		tools = append(tools, &Tool{
			Name:        "move_document",
			Title:       "Move document",
			Description: "Moves a document to a different location or reorders it within its current parent. Provide a collectionId to move to the root of a collection, a parentDocumentId to nest under another document, and/or an index to control position among siblings.",
			Annotations: destructive,
			Input: Schema{
				{Name: "id", Kind: String, Description: "The unique identifier of the document to move."},
				{Name: "collectionId", Kind: String, Optional: true, EmptyAsMissing: true, Description: `The destination collection ID, or ` + personal + ` for the user's personal collection. Required if parentDocumentId is not provided.`},
				{Name: "parentDocumentId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The ID of the document to nest this document under. The document will be moved to the parent's collection."},
				{Name: "index", Kind: Integer, Optional: true, Min: Int(0), Description: "The zero-based position to insert the document among its siblings. Use this to reorder documents within the same collection and parent. Omit to place at the end."},
			},
			Run: c.moveDocument,
		})
	}
	if c.can("documents.update") {
		owners := ownerIDs
		owners.Description = "The complete list of IDs of users responsible for the document, replacing any existing owners. Pass an empty array to remove all owners. Owners must be members or admins of the workspace, use list_users to find user IDs."
		tools = append(tools, &Tool{
			Name:        "update_document",
			Title:       "Update document",
			Description: `Updates an existing document by its ID. Only the fields provided will be updated. IMPORTANT: When editing an existing document's content, always prefer editMode "patch" with findText and text — this surgically replaces only the matched section and preserves all rich formatting (highlights, comments, table widths, etc) in the rest of the document. Using "replace" will overwrite the entire document and lose any formatting that cannot be represented in markdown.`,
			Annotations: destructive,
			Input: Schema{
				{Name: "id", Kind: String, Description: "The unique identifier of the document to update."},
				{Name: "title", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The new title for the document."},
				{Name: "text", Kind: String, Optional: true, Description: `The markdown content to apply. In "replace" mode this becomes the entire document. In "append"/"prepend" mode it is added to the end/beginning. In "patch" mode this is the replacement text for the matched findText.`},
				{Name: "editMode", Kind: String, Optional: true, Enum: []string{"replace", "append", "prepend", "patch"}, Description: `How to apply the text update. "replace" (default) replaces the entire document content. "append" adds text to the end. "prepend" adds text to the beginning. "patch" finds the exact markdown specified in findText and replaces only that portion, preserving the rest of the document including any rich formatting that cannot be represented in markdown.`},
				{Name: "findText", Kind: String, Optional: true, EmptyAsMissing: true, Description: `Required when editMode is "patch". The exact markdown substring to find in the document. This should be copied verbatim from the document's existing markdown content. The first occurrence will be replaced with the text parameter. Can span multiple blocks (paragraphs, headings, etc).`},
				{Name: "collectionId", Kind: String, Optional: true, EmptyAsMissing: true, Description: `The collection ID to publish a draft to, or ` + personal + ` for the user's personal collection. Required when publishing a draft that has no collection.`},
				{Name: "icon", Kind: String, Optional: true, Nullable: true, Description: "An icon for the document. Set to null to remove. " + iconDescription},
				{Name: "color", Kind: String, Optional: true, Nullable: true, Description: "The hex color for the document icon. Set to null to remove."},
				{Name: "publish", Kind: Boolean, Optional: true, Description: "Set to true to publish a draft document, or false to convert a published document back to a draft."},
				{Name: "fullWidth", Kind: Boolean, Optional: true, Description: "Whether the document should occupy full width of the screen."},
				owners,
			},
			Run: c.updateDocument,
		})
	}
	if c.can("documents.delete") {
		tools = append(tools, &Tool{
			Name:        "delete_document",
			Title:       "Delete document",
			Description: "Deletes a document by its ID. The document is moved to the trash and can be restored later. Set archive to true to archive the document instead of deleting it.",
			Annotations: destructive,
			Input: Schema{
				{Name: "id", Kind: String, Description: "The unique identifier of the document to delete."},
				{Name: "archive", Kind: Boolean, Optional: true, Description: "Set to true to archive the document instead of deleting it. Archived documents remain searchable in the archive view."},
				reasonField("document"),
			},
			Run: c.deleteDocument,
		})
	}
	if c.can("documents.restore") {
		tools = append(tools, &Tool{
			Name:        "restore_document",
			Title:       "Restore document",
			Description: "Restores an archived or trashed document, making it active again. Optionally provide a collectionId to restore the document into a different collection; otherwise it returns to its original collection.",
			Input: Schema{
				{Name: "id", Kind: String, Description: "The unique identifier of the document to restore."},
				{Name: "collectionId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The collection to restore the document into. Defaults to its original collection."},
			},
			Run: c.restoreDocument,
		})
	}
	return tools
}

// presentDocument is the tools' presentDocument without text or data: the
// API's document with absolute URLs.
func (c *call) presentDocument(doc map[string]any) map[string]any {
	delete(doc, "text")
	delete(doc, "data")
	return c.pathToURL(doc)
}

// documentMetadata is the presented document with its breadcrumb and
// public share URL, which fetch and patch updates return beside its text.
func (c *call) documentMetadata(doc map[string]any) (map[string]any, error) {
	id := asString(doc["id"])
	metadata := map[string]any{"document": c.presentDocument(doc)}
	b, err := c.breadcrumb(id, asString(doc["collectionId"]))
	if err != nil {
		return nil, err
	}
	if b != "" {
		metadata["breadcrumb"] = b
	}
	if err := c.addShareURL(metadata, "documentId", id); err != nil {
		return nil, err
	}
	return metadata, nil
}

func (c *call) listDocuments(args Args) (*Result, error) {
	query := args.String("query")
	var filters []map[string]any
	if query == "" {
		// Recent documents are listed through the search too, so access
		// control matches the search exactly.
		filters = append(filters, map[string]any{"field": "publishedAt", "operator": "isNotNull"})
	}
	if !args.Bool("includeArchived") {
		filters = append(filters, map[string]any{"field": "archivedAt", "operator": "isNull"})
	}

	// The input may be a urlId, so the id of the loaded collection is used.
	var (
		col          *policy.Collection
		collectionID string
		index        map[string]int
	)
	if id := args.String("collectionId"); id != "" {
		var err error
		if col, err = collections.Load(c.Request, c.E.App, id, "readDocument", false); err != nil {
			return nil, err
		}
		collectionID = col.Id
		index = siblingIndexes(documents.Structure(col.Record))
		filters = append(filters, map[string]any{"field": "collectionId", "operator": "eq", "value": collectionID})
	}
	ownerID := args.String("ownerId")
	if ownerID != "" {
		filters = append(filters, map[string]any{"field": "ownerIds", "operator": "eq", "value": ownerID})
	}

	body := args.copyTo(pageBody(args), "query")
	if len(filters) > 0 {
		body["filters"] = filters
	}
	var results []map[string]any
	if err := c.api("documents.search", body, &results, withoutText); err != nil {
		return nil, err
	}
	if query != "" {
		exact, err := c.exactDocument(query, collectionID, ownerID)
		if err != nil {
			return nil, err
		}
		if exact != nil {
			rest := []map[string]any{{"document": exact}}
			for _, r := range results {
				if doc, _ := r["document"].(map[string]any); doc["id"] != exact["id"] {
					rest = append(rest, r)
				}
			}
			results = rest
		}
	}

	refs := make([]docRef, len(results))
	ids := make([]string, len(results))
	for i, r := range results {
		doc, _ := r["document"].(map[string]any)
		ids[i] = asString(doc["id"])
		refs[i] = docRef{id: ids[i], collectionID: asString(doc["collectionId"])}
	}
	var known []*policy.Collection
	if col != nil {
		known = append(known, col)
	}
	breadcrumbs, err := c.breadcrumbs(refs, known...)
	if err != nil {
		return nil, err
	}
	shares, err := c.shareURLs("documentId", ids)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(results))
	for i, r := range results {
		doc, _ := r["document"].(map[string]any)
		item := map[string]any{"document": c.presentDocument(doc)}
		if query != "" && r["context"] != nil {
			item["context"] = r["context"]
		}
		if b, ok := breadcrumbs[ids[i]]; ok {
			item["breadcrumb"] = b
		}
		if u, ok := shares[ids[i]]; ok {
			item["shareUrl"] = u
		}
		if n, ok := index[ids[i]]; ok {
			item["index"] = n
		}
		out[i] = item
	}
	return SuccessList(out), nil
}

// exactDocument is the document a query names by id or urlId, presented,
// when the actor can read it and it passes the collection and owner
// filters, so an exact match leads the results; otherwise nil.
func (c *call) exactDocument(query, collectionID, ownerID string) (map[string]any, error) {
	if id, urlID := urls.ParseID(query); id == "" && urlID == "" {
		return nil, nil
	}
	doc, err := documents.Load(c.Request, c.E.App, query, "read", false)
	if forbidden(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if collectionID != "" && doc.GetString("outlineCollectionId") != collectionID {
		return nil, nil
	}
	if ownerID != "" && !slices.Contains(doc.GetStringSlice("ownerIds"), ownerID) &&
		(doc.Collection == nil || !slices.Contains(doc.Collection.GetStringSlice("ownerIds"), ownerID)) {
		return nil, nil
	}

	// The text is not returned, so it is not converted (see withoutText).
	p := *c.Present
	p.APIVersion = 3
	return p.Document(c.Ctx, doc, present.DocumentOptions{})
}

func (c *call) listCollectionDocuments(args Args) (*Result, error) {
	var tree []documents.Node
	if err := c.api("collections.documents", map[string]any{"id": args.String("collectionId")}, &tree); err != nil {
		return nil, err
	}
	return SuccessList(c.presentNavigationNodes(tree)), nil
}

// documentWritten is the answer of the tools that write a document, from
// the API's presented document: its id, title and absolute URL, and its
// location.
func (c *call) documentWritten(doc map[string]any) (*Result, error) {
	id := asString(doc["id"])
	b, err := c.breadcrumb(id, asString(doc["collectionId"]))
	if err != nil {
		return nil, err
	}
	out := map[string]any{"success": true, "id": id, "title": doc["title"], "url": c.absolute(asString(doc["url"]))}
	if b != "" {
		out["breadcrumb"] = b
	}
	return Success(out), nil
}

// withSourceMetadata sets the sourceMetadata of the document that
// documents.create makes.
func withSourceMetadata(meta map[string]any) apiOption {
	return func(r *http.Request) {
		*r = *r.WithContext(documents.WithSourceMetadata(r.Context(), meta))
	}
}

// textAsSent sets documents.WithTextAsSent.
func textAsSent(r *http.Request) {
	*r = *r.WithContext(documents.WithTextAsSent(r.Context()))
}

// collectionUUID is the uuid of the collection id names, or of the actor's
// personal collection for "personal".
func (c *call) collectionUUID(id string) (string, error) {
	if id == documents.PersonalCollectionID {
		col, err := collections.LoadPersonal(c.Request, c.E.App)
		if err != nil {
			return "", err
		}
		return col.Id, nil
	}
	return c.uuidOf(id, collections.Find)
}

// withImport makes documents.create import file instead of taking text.
func withImport(file content.ImportFile) apiOption {
	return func(r *http.Request) {
		*r = *r.WithContext(documents.WithImport(r.Context(), file))
	}
}

func (c *call) createDocument(args Args) (*Result, error) {
	html := args.String("format") == "html"
	body := args.copyTo(map[string]any{"publish": !args.Has("publish") || args.Bool("publish")},
		"title", "icon", "color", "fullWidth", "ownerIds")
	if !html {
		body = args.copyTo(body, "text")
	}

	// The API takes uuids, where the tool also takes urlIds. A parent
	// decides the collection, so the collection is only resolved when there
	// is none, as authorizeDocumentCreate does.
	var err error
	if id := args.String("parentDocumentId"); id != "" {
		if body["parentDocumentId"], err = c.uuidOf(id, documents.Find); err != nil {
			return nil, err
		}
	} else if id := args.String("collectionId"); id == documents.PersonalCollectionID {
		// documents.create creates the personal collection in its own
		// transaction.
		body["collectionId"] = id
	} else if id != "" {
		if body["collectionId"], err = c.collectionUUID(id); err != nil {
			return nil, err
		}
	}
	if id := args.String("templateId"); id != "" {
		if body["templateId"], err = c.uuidOf(id, documents.Find); err != nil {
			return nil, err
		}
	}
	opts := []apiOption{withoutText, textAsSent}
	switch name := args.String("sourceFileName"); {
	case html:
		// Parsing HTML is DocumentImportTask's, which documents.create
		// runs with the import (documents.WithImport).
		if name == "" {
			name = "document.html"
		}
		opts = append(opts, withImport(content.ImportFile{Data: []byte(args.String("text")), FileName: name, MimeType: "text/html"}))
	case name != "":
		opts = append(opts, withSourceMetadata(map[string]any{"fileName": name, "mimeType": "text/markdown"}))
	}
	var created map[string]any
	if err := c.api("documents.create", body, &created, opts...); err != nil {
		return nil, err
	}
	return c.documentWritten(created)
}

func (c *call) moveDocument(args Args) (*Result, error) {
	id, err := c.uuidOf(args.String("id"), documents.Find)
	if err != nil {
		return nil, err
	}
	body := args.copyTo(map[string]any{"id": id}, "index")

	// A parent decides the collection, so the personal collection is only
	// resolved when there is none.
	switch {
	case args.Has("parentDocumentId"):
		parentID, err := c.uuidOf(args.String("parentDocumentId"), documents.Find)
		if err != nil {
			return nil, err
		}
		if parentID == id {
			// The document is authorized first, as the Node tool loads it
			// with the move check before comparing it with the parent.
			if _, err := documents.Load(c.Request, c.E.App, id, "move", false); err != nil {
				return nil, err
			}
			return nil, api.ValidationError("Cannot nest a document inside itself")
		}
		body["parentDocumentId"] = parentID
	case args.Has("collectionId"):
		target := args.String("collectionId")
		if target == documents.PersonalCollectionID {
			// The personal collection is created in a transaction of its
			// own, so the move is authorized first, as the Node tool does,
			// and the collection is only created for those who may move the
			// document.
			if _, err := documents.Load(c.Request, c.E.App, id, "move", false); err != nil {
				return nil, err
			}
		}
		if body["collectionId"], err = c.collectionUUID(target); err != nil {
			return nil, err
		}
	default:
		return nil, api.ValidationError("Either collectionId or parentDocumentId is required")
	}
	var moved struct{ Documents []map[string]any }
	if err := c.api("documents.move", body, &moved, withoutText); err != nil {
		return nil, err
	}

	// The moved documents are the document and its descendants.
	for _, doc := range moved.Documents {
		if doc["id"] == id {
			return c.documentWritten(doc)
		}
	}
	return nil, api.NotFoundError()
}

// validateEdit is update_document's check of the edit parameters, which
// fails before anything is read or written.
func validateEdit(args Args) error {
	mode, text := args.String("editMode"), args.String("text")
	switch {
	case (mode == "" || mode == "replace") && args.Has("findText"):
		return api.ValidationError(`findText cannot be used with replace editMode. Use editMode "patch" instead.`)
	case (mode == "append" || mode == "prepend") && text == "":
		return api.ValidationError("text is required when using append, prepend, or editMode")
	case mode == "patch" && !args.Has("text"):
		return api.ValidationError("text is required when using patch editMode")
	case mode == "patch" && !args.Has("findText"):
		return api.ValidationError("findText is required when using patch editMode")
	}
	return nil
}

func (c *call) updateDocument(args Args) (*Result, error) {
	if err := validateEdit(args); err != nil {
		return nil, err
	}
	id := args.String("id")
	if args.Has("publish") && !args.Bool("publish") {
		var unpublished map[string]any
		if err := c.api("documents.unpublish", map[string]any{"id": id, "detach": false}, &unpublished, withoutText); err != nil {
			return nil, err
		}
		return c.documentWritten(unpublished)
	}

	// The document is read with the update check first, as the tool does,
	// so the personal collection is only created for those who may
	// update it.
	stored, err := documents.Load(c.Request, c.E.App, id, "update", false)
	if err != nil {
		return nil, err
	}
	body := args.copyTo(map[string]any{"id": stored.Id},
		"title", "text", "editMode", "findText", "icon", "color", "publish", "fullWidth", "ownerIds")

	// The collection is only used when publishing a draft that has none
	// (authorizeDocumentPublish), so it is only looked up then; otherwise it
	// is left out, as the Node tool ignores it.
	if target := args.String("collectionId"); target != "" &&
		args.Bool("publish") && stored.GetString("outlineCollectionId") == "" {
		// The personal collection is created in a transaction of its own,
		// so owners are authorized first, as the Node tool does.
		if target == documents.PersonalCollectionID && args.Has("ownerIds") &&
			!policy.CanDocument(c.Actor, "manageOwners", stored) {
			return nil, api.AuthorizationError()
		}
		if body["collectionId"], err = c.collectionUUID(target); err != nil {
			return nil, err
		}
	}

	// A patch echoes the resulting content back, for the caller to verify
	// what was applied; the other modes do not use the text.
	patch := args.String("editMode") == "patch"
	var opts []apiOption
	if !patch {
		opts = append(opts, withoutText)
	}
	var updated map[string]any
	if err := c.api("documents.update", body, &updated, opts...); err != nil {
		return nil, err
	}

	// Every save increments the revision count, so an unchanged count means
	// nothing was written, which fails rather than reads as done.
	if updated["revision"] == float64(stored.GetInt("revisionCount")) {
		return ErrorResult("The update resulted in no changes to the document. Ensure at least one field is provided and differs from the current document."), nil
	}
	if !patch {
		return c.documentWritten(updated)
	}
	text := asString(updated["text"])
	metadata, err := c.documentMetadata(updated)
	if err != nil {
		return nil, err
	}
	return &Result{Content: []Content{JSONText(metadata), Text(text)}}, nil
}

func (c *call) deleteDocument(args Args) (*Result, error) {
	method := "documents.delete"
	if args.Bool("archive") {
		method = "documents.archive"
	}
	if err := c.api(method, args.copyTo(map[string]any{"id": args.String("id")}, "reason"), nil); err != nil {
		return nil, err
	}
	return Success(map[string]bool{"success": true}), nil
}

func (c *call) restoreDocument(args Args) (*Result, error) {
	doc, err := documents.Load(c.Request, c.E.App, args.String("id"), "read", true)
	if err != nil {
		return nil, err
	}
	if doc.GetString("deletedAt") == "" && doc.GetString("archivedAt") == "" {
		return nil, api.ValidationError("Document is not archived or trashed")
	}
	body := map[string]any{"id": doc.Id}
	if id := args.String("collectionId"); id != "" {
		if body["collectionId"], err = c.uuidOf(id, collections.Find); err != nil {
			return nil, err
		}
	}
	var restored map[string]any
	if err := c.api("documents.restore", body, &restored, withoutText); err != nil {
		return nil, err
	}
	return c.documentWritten(restored)
}
