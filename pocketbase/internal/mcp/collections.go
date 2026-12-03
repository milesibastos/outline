package mcp

import (
	"slices"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// This file ports server/mcp/tools/collections.ts.

const iconDescription = "May be an emoji or a named icon; read the outline://icons resource for the list of available icon names."

// destructive are the hints of a tool that changes or removes data.
var destructive = Annotations{DestructiveHint: true}

func collectionTools(c *call) []*Tool {
	var tools []*Tool
	if c.can("collections.list") {
		tools = append(tools, &Tool{
			Name:        "list_collections",
			Title:       "List collections",
			Description: "Lists all collections the authenticated user has access to. Returns a summary of each collection.",
			Annotations: ReadOnly,
			Input: append(Schema{
				{Name: "query", Kind: String, Optional: true, EmptyAsMissing: true, Description: "An optional search query to filter collections by name."},
			}, pagination...),
			Run: c.listCollections,
		})
	}
	ownerIDs := Field{Name: "ownerIds", Kind: StringArray, Optional: true, Format: "uuid", MaxLength: collections.MaxOwners}
	if c.can("collections.create") {
		owners := ownerIDs
		owners.Description = "The IDs of users responsible for the collection, they also own every document in it. Owners must be members or admins of the workspace, use list_users to find user IDs."
		tools = append(tools, &Tool{
			Name:        "create_collection",
			Title:       "Create collection",
			Description: "Creates a new collection. Collections are used to organize documents.",
			Input: Schema{
				{Name: "name", Kind: String, Description: "The name of the collection."},
				{Name: "description", Kind: String, Optional: true, Description: "A markdown description for the collection."},
				{Name: "icon", Kind: String, Optional: true, EmptyAsMissing: true, Description: "An icon for the collection. " + iconDescription},
				{Name: "color", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The hex color for the collection icon, e.g. #FF0000."},
				owners,
			},
			Run: c.createCollection,
		})
	}
	if c.can("collections.update") {
		owners := ownerIDs
		owners.Description = "The complete list of IDs of users responsible for the collection, replacing any existing owners. Pass an empty array to remove all owners. Owners must be members or admins of the workspace, use list_users to find user IDs."
		tools = append(tools, &Tool{
			Name:        "update_collection",
			Title:       "Update collection",
			Description: "Updates an existing collection by its ID. Only the fields provided will be updated.",
			Annotations: destructive,
			Input: Schema{
				{Name: "id", Kind: String, Description: "The unique identifier of the collection to update."},
				{Name: "name", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The new name for the collection."},
				{Name: "description", Kind: String, Optional: true, Description: "The new markdown description for the collection."},
				{Name: "icon", Kind: String, Optional: true, Nullable: true, Description: "An icon for the collection. Set to null to remove. " + iconDescription},
				{Name: "color", Kind: String, Optional: true, Nullable: true, Description: "The hex color for the collection icon. Set to null to remove."},
				owners,
			},
			Run: c.updateCollection,
		})
	}
	if c.can("collections.delete") {
		tools = append(tools, &Tool{
			Name:        "delete_collection",
			Title:       "Delete collection",
			Description: "Deletes a collection by its ID. Non-archived documents within the collection will also be deleted. Set archive to true to archive the collection instead of deleting it.",
			Annotations: destructive,
			Input: Schema{
				{Name: "id", Kind: String, Description: "The unique identifier of the collection to delete."},
				{Name: "archive", Kind: Boolean, Optional: true, Description: "Set to true to archive the collection instead of deleting it. All documents within the collection will also be archived."},
				reasonField("collection"),
			},
			Run: c.deleteCollection,
		})
	}
	return tools
}

// reasonField is the reason input of the delete tools.
func reasonField(model string) Field {
	return Field{
		Name: "reason", Kind: String, Optional: true, Nullable: true, Trim: true, MaxLength: collections.MaxReasonLength,
		Description: "A plain text reason for archiving or deleting the " + model + ". Omit to keep the existing reason, or use null or an empty string to clear it.",
	}
}

// presentCollection is the tools' presentCollection: the API's collection
// with its markdown description and no data, and whether it is the actor's
// personal collection.
func presentCollection(collection map[string]any) map[string]any {
	delete(collection, "data")
	collection["isPersonal"] = collection["ownerId"] != nil
	return collection
}

func (c *call) listCollections(args Args) (*Result, error) {
	var listed []map[string]any
	if err := c.api("collections.list", args.copyTo(pageBody(args), "query"), &listed); err != nil {
		return nil, err
	}
	if query := args.String("query"); query != "" {
		var err error
		if listed, err = c.exactFirst(listed, query); err != nil {
			return nil, err
		}
	}

	ids := make([]string, len(listed))
	for i, col := range listed {
		ids[i] = asString(col["id"])
	}
	shareURLs, err := c.shareURLs("outlineCollectionId", ids)
	if err != nil {
		return nil, err
	}
	for i, col := range listed {
		c.pathToURL(presentCollection(col))
		if u, ok := shareURLs[ids[i]]; ok {
			col["shareUrl"] = u
		}
	}
	return SuccessList(listed), nil
}

// exactFirst puts first the collection that the query names by id or
// urlId, when the actor can read its documents, so an exact match leads
// the results.
func (c *call) exactFirst(listed []map[string]any, query string) ([]map[string]any, error) {
	col, err := c.collection(query, "readDocument")
	if err != nil || col == nil {
		return listed, err
	}
	match := slices.IndexFunc(listed, func(m map[string]any) bool { return m["id"] == col.Id })
	if match >= 0 {
		return append(append([]map[string]any{listed[match]}, listed[:match]...), listed[match+1:]...), nil
	}
	presented, err := c.Present.Collection(c.Ctx, col.Record, present.CollectionOptions{IncludeText: true, OmitData: true})
	if err != nil {
		return nil, err
	}
	return append([]map[string]any{presented}, listed...), nil
}

// written is the answer of the tools that create or update a collection.
func (c *call) written(collection map[string]any) *Result {
	return Success(map[string]any{
		"success": true,
		"id":      collection["id"],
		"name":    collection["name"],
		"url":     c.absolute(asString(collection["url"])),
	})
}

func (c *call) createCollection(args Args) (*Result, error) {
	// Node builds the collection without a sort, so it gets the column
	// default rather than collections.create's.
	body := args.copyTo(map[string]any{"name": args.String("name"), "permission": nil, "sort": collections.ColumnSort()},
		"description", "icon", "color", "ownerIds")
	var created map[string]any
	if err := c.api("collections.create", body, &created); err != nil {
		return nil, err
	}
	return c.written(created), nil
}

func (c *call) updateCollection(args Args) (*Result, error) {
	id := args.String("id")
	changed, err := c.collectionChanges(id, args)
	if err != nil {
		return nil, err
	}
	if !changed {
		return ErrorResult("The update resulted in no changes to the collection. Ensure at least one field is provided and differs from the current collection."), nil
	}
	body := args.copyTo(map[string]any{"id": id}, "name", "description", "icon", "color", "ownerIds")
	var updated map[string]any
	if err := c.api("collections.update", body, &updated); err != nil {
		return nil, err
	}
	return c.written(updated), nil
}

// collectionChanges tells whether the arguments change the collection, so
// a write that changes nothing fails instead of reading as done. The actor
// is authorized first, as in the Node tool, so the answer tells nothing of
// a collection they may not update.
func (c *call) collectionChanges(id string, args Args) (bool, error) {
	col, err := collections.Load(c.Request, c.E.App, id, "update", true)
	if err != nil {
		return false, err
	}
	if args.Has("ownerIds") && !policy.CanCollection(c.Actor, "manageOwners", col) {
		return false, api.AuthorizationError()
	}
	changed := func(key string) bool { return args.Has(key) && args.String(key) != col.GetString(key) }
	return args.Has("name") && strings.TrimSpace(args.String("name")) != col.GetString("name") ||
		changed("description") || changed("icon") || changed("color") ||
		args.Has("ownerIds") && !collections.SameSet(args.Strings("ownerIds"), col.GetStringSlice("ownerIds")), nil
}

func (c *call) deleteCollection(args Args) (*Result, error) {
	body := args.copyTo(map[string]any{"id": args.String("id")}, "reason")
	method := "collections.delete"
	if args.Bool("archive") {
		method = "collections.archive"
	}
	if err := c.api(method, body, nil); err != nil {
		return nil, err
	}
	return Success(map[string]bool{"success": true}), nil
}
