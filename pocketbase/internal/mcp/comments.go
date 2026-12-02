package mcp

import (
	"encoding/json"
	"reflect"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports server/mcp/tools/comments.ts.

func commentTools(c *call) []*Tool {
	var tools []*Tool
	if c.can("comments.list") {
		tools = append(tools, &Tool{
			Name:        "list_comments",
			Title:       "List comments",
			Description: "Lists comments the user has access to. Requires at least one of documentId or collectionId. Optionally filter by parent comment or resolution status.",
			Annotations: ReadOnly,
			Input: append(Schema{
				{Name: "documentId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The document ID to list comments for."},
				{Name: "collectionId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The collection ID to list comments for."},
				{Name: "parentCommentId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "A parent comment ID to list only the replies in that thread."},
				{Name: "statusFilter", Kind: StringArray, Optional: true, Enum: []string{"resolved", "unresolved"}, Description: "Filter by resolution status: resolved, unresolved, or both."},
			}, pagination...),
			Run: c.listComments,
		})
	}
	if c.can("comments.create") {
		tools = append(tools, &Tool{
			Name:        "create_comment",
			Title:       "Create comment",
			Description: "Creates a new comment on a document. Provide the comment content as markdown text. Optionally nest it as a reply under an existing comment.",
			Input: Schema{
				{Name: "documentId", Kind: String, Description: "The document ID to comment on."},
				{Name: "text", Kind: String, Description: "The markdown text content of the comment."},
				{Name: "parentCommentId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "The ID of a top-level comment to reply to, replies cannot be nested. Omit for a top-level comment."},
				{Name: "anchorText", Kind: String, Optional: true, EmptyAsMissing: true, Description: "A plain text substring of the document to anchor this comment to as an inline comment. The first occurrence is used unless anchorPrefix or anchorSuffix is provided, omit for a general document comment."},
				{Name: "anchorPrefix", Kind: String, Optional: true, EmptyAsMissing: true, Description: "Only provide this if anchorText appears more than once in the document and you need to target a specific occurrence. Plain text that immediately precedes anchorText."},
				{Name: "anchorSuffix", Kind: String, Optional: true, EmptyAsMissing: true, Description: "Only provide this if anchorText appears more than once in the document and you need to target a specific occurrence. Plain text that immediately follows anchorText."},
			},
			Run: c.createComment,
		})
	}
	if c.can("comments.update") {
		tools = append(tools, &Tool{
			Name:        "update_comment",
			Title:       "Update comment",
			Description: "Updates an existing comment by its ID. Can update the text content, resolve or unresolve the comment thread, or both. Only top-level comments (not replies) can be resolved or unresolved.",
			Annotations: destructive,
			Input: Schema{
				{Name: "id", Kind: String, Description: "The unique identifier of the comment to update."},
				{Name: "text", Kind: String, Optional: true, Description: "The new markdown text content of the comment."},
				{Name: "status", Kind: String, Optional: true, Enum: []string{"resolved", "unresolved"}, Description: "Set to 'resolved' to resolve or 'unresolved' to unresolve a top-level comment thread."},
			},
			Run: c.updateComment,
		})
	}
	if c.can("comments.delete") {
		tools = append(tools, &Tool{
			Name:        "delete_comment",
			Title:       "Delete comment",
			Description: "Deletes a comment by its ID. The user must be the comment author or a team admin.",
			Annotations: destructive,
			Input: Schema{
				{Name: "id", Kind: String, Description: "The unique identifier of the comment to delete."},
			},
			Run: c.deleteComment,
		})
	}
	return tools
}

func (c *call) listComments(args Args) (*Result, error) {
	offset, limit := page(args)
	body := map[string]any{"offset": offset, "limit": limit, "includeAnchorText": true}
	for _, key := range []string{"documentId", "collectionId", "parentCommentId", "statusFilter"} {
		if args.Has(key) {
			body[key] = args[key]
		}
	}
	var comments []map[string]any
	if err := c.api("comments.list", body, &comments); err != nil {
		return nil, err
	}
	for _, comment := range comments {
		if err := c.presentComment(comment); err != nil {
			return nil, err
		}
	}
	return SuccessList(comments), nil
}

// presentComment is presentCommentWithText: the API's comment with its
// text as markdown in place of its data.
func (c *call) presentComment(comment map[string]any) error {
	data, err := json.Marshal(comment["data"])
	if err != nil {
		return err
	}
	delete(comment, "data")
	text, err := c.deps.Content.ProsemirrorToMarkdown(c.Ctx, content.Data(data), "")
	comment["text"] = text
	return err
}

func (c *call) createComment(args Args) (*Result, error) {
	// The API takes the document's uuid, where the tool also takes a urlId.
	doc, err := records.FindByPk(c.E.App, "documents", args.String("documentId"), false)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, api.AuthorizationError()
	}
	body := map[string]any{"documentId": doc.Id, "text": args.String("text")}
	for _, key := range []string{"parentCommentId", "anchorText", "anchorPrefix", "anchorSuffix"} {
		if args.Has(key) {
			body[key] = args[key]
		}
	}
	var created map[string]any
	if err := c.api("comments.create", body, &created); err != nil {
		return nil, err
	}
	return commentWritten(created), nil
}

// commentWritten is the answer of the tools that write a comment.
func commentWritten(comment map[string]any) *Result {
	return Success(map[string]any{"success": true, "id": comment["id"], "documentId": comment["documentId"]})
}

func (c *call) updateComment(args Args) (*Result, error) {
	id := args.String("id")
	textChanged, err := c.commentTextChanged(id, args)
	if err != nil {
		return nil, err
	}
	if !textChanged && !args.Has("status") {
		return ErrorResult("The update resulted in no changes to the comment. Ensure at least one field is provided and differs from the current comment."), nil
	}
	var written map[string]any
	if textChanged {
		if err := c.api("comments.update", map[string]any{"id": id, "text": args.String("text")}, &written); err != nil {
			return nil, err
		}
	}
	switch args.String("status") {
	case "resolved":
		err = c.api("comments.resolve", map[string]any{"id": id}, &written)
	case "unresolved":
		err = c.api("comments.unresolve", map[string]any{"id": id}, &written)
	}
	if err != nil {
		return nil, err
	}
	return commentWritten(written), nil
}

// commentTextChanged tells whether the text argument changes the comment's
// data, as Comment.changed() does after it is parsed.
func (c *call) commentTextChanged(id string, args Args) (bool, error) {
	if !args.Has("text") {
		return false, nil
	}
	rec, err := c.E.App.FindRecordById("comments", id)
	if err != nil {
		// The API answers a missing comment.
		return true, nil
	}
	prepared, err := c.deps.Content.(content.Comments).PrepareComment(c.Ctx, nil, args.String("text"))
	if err != nil {
		// The API reports invalid text.
		return true, nil
	}
	var before, after any
	_ = json.Unmarshal([]byte(rec.GetString("data")), &before)
	_ = json.Unmarshal(prepared, &after)
	return !reflect.DeepEqual(before, after), nil
}

func (c *call) deleteComment(args Args) (*Result, error) {
	if err := c.api("comments.delete", map[string]any{"id": args.String("id")}, nil); err != nil {
		return nil, err
	}
	return Success(map[string]bool{"success": true}), nil
}
