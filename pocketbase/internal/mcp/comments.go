package mcp

import (
	"database/sql"
	"errors"

	"golang.org/x/sync/errgroup"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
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
	body := args.copyTo(pageBody(args), "documentId", "collectionId", "parentCommentId", "statusFilter")
	body["includeAnchorText"] = true
	var comments []map[string]any
	if err := c.api("comments.list", body, &comments); err != nil {
		return nil, err
	}

	// Each comment's text is a sidecar call, made a few at a time.
	var g errgroup.Group
	g.SetLimit(content.SidecarConcurrency)
	for _, comment := range comments {
		g.Go(func() error { return c.presentComment(comment) })
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return SuccessList(comments), nil
}

// presentComment is presentCommentWithText: the API's comment with its
// text as markdown in place of its data.
func (c *call) presentComment(comment map[string]any) error {
	text, err := c.markdown(comment["data"])
	delete(comment, "data")
	comment["text"] = text
	return err
}

func (c *call) createComment(args Args) (*Result, error) {
	documentID, err := c.uuidOf(args.String("documentId"), documents.Find)
	if err != nil {
		return nil, err
	}

	// The Node tool ignores anchorPrefix and anchorSuffix without
	// anchorText, where the route refuses them.
	keys := []string{"parentCommentId", "anchorText"}
	if args.Has("anchorText") {
		keys = append(keys, "anchorPrefix", "anchorSuffix")
	}
	body := args.copyTo(map[string]any{"documentId": documentID, "text": args.String("text")}, keys...)

	// The Node tool parses the text without copying its images.
	var created map[string]any
	if err := c.api("comments.create", body, &created, textAsSent); err != nil {
		return nil, err
	}
	return commentWritten(created), nil
}

// commentWritten is the answer of the tools that write a comment.
func commentWritten(comment map[string]any) *Result {
	return Success(map[string]any{"success": true, "id": comment["id"], "documentId": comment["documentId"]})
}

// statusActions are the comment policy actions of update_comment's status
// values, and the API methods that apply them.
var statusActions = map[string]struct{ action, method string }{
	"resolved":   {"resolve", "comments.resolve"},
	"unresolved": {"unresolve", "comments.unresolve"},
}

func (c *call) updateComment(args Args) (*Result, error) {
	id := args.String("id")
	if u, ok := urls.CanonicalUUID(id); ok {
		id = u
	}
	const unchanged = "The update resulted in no changes to the comment. Ensure at least one field is provided and differs from the current comment."
	if !args.Has("text") && !args.Has("status") {
		// The actor must still be allowed to read the comment, so an
		// authorization error comes first, as in the Node tool.
		if err := c.authorizeComment(id, "read", "read"); err != nil {
			return nil, err
		}
		return ErrorResult(unchanged), nil
	}
	status, hasStatus := statusActions[args.String("status")]

	// The Node tool authorizes every change before it saves any, so a
	// status change that would be refused must leave the text as it was.
	if hasStatus && args.Has("text") {
		if err := c.authorizeComment(id, status.action, "update"); err != nil {
			return nil, err
		}
	}
	var written map[string]any
	if args.Has("text") {
		// The route saves only a change, so unchanged stored data means the
		// text was the comment's own. The Node tool parses the text without
		// copying its images.
		before := c.commentData(id)
		if err := c.api("comments.update", map[string]any{"id": id, "text": args.String("text")}, &written, textAsSent); err != nil {
			return nil, err
		}
		if !hasStatus && before != "" && c.commentData(id) == before {
			return ErrorResult(unchanged), nil
		}
	}
	if hasStatus {
		if err := c.api(status.method, map[string]any{"id": id}, &written); err != nil {
			return nil, err
		}
	}
	return commentWritten(written), nil
}

// commentData is the stored data of a comment, "" when it is missing.
func (c *call) commentData(id string) string {
	rec, err := c.E.App.FindRecordById("comments", id)
	if err != nil {
		return ""
	}
	return rec.GetString("data")
}

// authorizeComment checks the action on a comment and the document action
// on its document, as the comments routes do, without calling one. Like
// the routes, it needs commenting enabled and a uuid id.
func (c *call) authorizeComment(id, action, documentAction string) error {
	if !policy.CommentingEnabled(c.Actor) {
		return api.ValidationError("Commenting is currently disabled")
	}
	if _, ok := urls.CanonicalUUID(id); !ok {
		return api.ValidationError("id: Invalid UUID")
	}
	app := c.E.App
	comment, err := records.FindByPk(app, "comments", id, false)
	if err != nil {
		return err
	}
	if comment == nil {
		return api.NotFoundError()
	}
	author, err := app.FindRecordById("users", comment.GetString("createdById"))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !policy.CanComment(c.Actor, action, comment, author) {
		return api.AuthorizationError()
	}
	doc, err := documents.Find(app, comment.GetString("documentId"), false)
	if err != nil {
		return err
	}
	if doc == nil || doc.GetBool("template") {
		return api.AuthorizationError()
	}
	d, err := policy.LoadDocument(app, c.Actor, doc)
	if err != nil {
		return err
	}
	if !policy.CanDocument(c.Actor, documentAction, d) {
		return api.AuthorizationError()
	}
	return nil
}

func (c *call) deleteComment(args Args) (*Result, error) {
	if err := c.api("comments.delete", map[string]any{"id": args.String("id")}, nil); err != nil {
		return nil, err
	}
	return Success(map[string]bool{"success": true}), nil
}
