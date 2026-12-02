package mcp

import (
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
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
	offset, limit := page(args)
	query := args.String("query")
	body := map[string]any{"offset": offset, "limit": limit}
	if query != "" {
		body["query"] = query
	}
	var listed []map[string]any
	if err := c.api("collections.list", body, &listed); err != nil {
		return nil, err
	}

	// A query that looks like a collection's id or urlId is also looked
	// up directly, so the exact match comes first.
	if id, urlID := urls.ParseID(query); id != "" || urlID != "" {
		match, err := c.exactCollection(query)
		if err != nil {
			return nil, err
		}
		if match != nil {
			rest := []map[string]any{match}
			for _, col := range listed {
				if col["id"] != match["id"] {
					rest = append(rest, col)
				}
			}
			listed = rest
		}
	}

	ids := make([]string, len(listed))
	for i, col := range listed {
		ids[i], _ = col["id"].(string)
	}
	shareURLs, err := c.shareURLs("outlineCollectionId", ids)
	if err != nil {
		return nil, err
	}
	for i, col := range listed {
		col = c.pathToURL(presentCollection(col))
		if u, ok := shareURLs[ids[i]]; ok {
			col["shareUrl"] = u
		}
	}
	return SuccessList(listed), nil
}

// exactCollection is the collection with the id or urlId when the actor
// can read its documents, presented, or nil.
func (c *call) exactCollection(id string) (map[string]any, error) {
	app := c.E.App
	rec, err := collections.Find(app, id, false)
	if err != nil || rec == nil {
		return nil, err
	}
	col, err := policy.LoadCollection(app, c.Actor, rec)
	if err != nil {
		return nil, err
	}
	if !policy.CanCollection(c.Actor, "readDocument", col) {
		return nil, nil
	}
	return c.Present.Collection(c.Ctx, rec, present.CollectionOptions{IncludeText: true, OmitData: true})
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
	body := map[string]any{"name": args.String("name"), "permission": nil}
	for _, key := range []string{"description", "icon", "color", "ownerIds"} {
		if args.Has(key) {
			body[key] = args[key]
		}
	}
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
	body := map[string]any{"id": id}
	for _, key := range []string{"name", "description", "icon", "color", "ownerIds"} {
		if args.Has(key) {
			body[key] = args[key]
		}
	}
	var updated map[string]any
	if err := c.api("collections.update", body, &updated); err != nil {
		return nil, err
	}
	return c.written(updated), nil
}

// collectionChanges tells whether the arguments change the collection, so
// a write that changes nothing fails instead of reading as done. When they
// do not, the actor must still be allowed to update it, so an
// authorization error comes first, as in the Node tool.
func (c *call) collectionChanges(id string, args Args) (bool, error) {
	rec, err := collections.Find(c.E.App, id, false)
	if err != nil || rec == nil {
		// The API answers a missing collection.
		return true, err
	}
	str := func(key string) string { return asString(args[key]) }
	switch {
	case args.Has("name") && strings.TrimSpace(str("name")) != rec.GetString("name"),
		args.Has("description") && str("description") != rec.GetString("description"),
		args.Has("icon") && str("icon") != rec.GetString("icon"),
		args.Has("color") && str("color") != rec.GetString("color"),
		args.Has("ownerIds") && !collections.SameSet(args.Strings("ownerIds"), rec.GetStringSlice("ownerIds")):
		return true, nil
	}
	_, err = collections.Load(c.Request, c.E.App, id, "update", true)
	return false, err
}

func (c *call) deleteCollection(args Args) (*Result, error) {
	body := map[string]any{"id": args.String("id")}
	if args.Has("reason") {
		body["reason"] = args["reason"]
	}
	method := "collections.delete"
	if args.Bool("archive") {
		method = "collections.archive"
	}
	if err := c.api(method, body, nil); err != nil {
		return nil, err
	}
	return Success(map[string]bool{"success": true}), nil
}
