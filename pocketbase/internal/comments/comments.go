// Package comments ports Outline's comments.* and reactions.* API endpoints
// (server/routes/api/comments, reactions) and the Comment model's hooks.
//
// Comment content needs the editor's comment schema, so parsing markdown,
// validating data, anchoring inline comments and reading anchor texts go
// through the Node sidecar (content.Comments, server/sidecar/comments.ts).
// Reactions are written through internal/repo, which keeps the comment's
// reaction summary.
//
// Comments are paranoid in Outline: deleting one sets deletedAt, and every
// query here leaves deleted comments out.
package comments

import (
	"database/sql"
	"errors"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"golang.org/x/sync/errgroup"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

const commentsName = "comments"

// Audited are the collections the comments.* endpoints write that no other
// group audits. Reactions are audited by internal/repo.
var Audited = []string{commentsName}

// Register binds the Comment model's hooks and the comments.* and
// reactions.* endpoints. deps must already have its defaults applied, and
// its Content must implement content.Comments, as the sidecar and the stub
// do.
func Register(app core.App, deps service.Deps) {
	conv, ok := deps.Content.(content.Comments)
	if !ok {
		panic("comments: deps.Content does not implement content.Comments")
	}
	h := &handlers{deps: deps, conv: conv}
	bindHooks(app)
	perMinute := &service.Limit{Requests: 25, Window: time.Minute}
	routes := []service.Route{
		{Name: "comments.create", Fn: enabled(h.create), Limit: perMinute},
		{Name: "comments.info", Fn: enabled(h.info)},
		{Name: "comments.list", Fn: enabled(h.list), Paginate: true},
		{Name: "comments.update", Fn: enabled(h.update)},
		{Name: "comments.delete", Fn: enabled(h.delete)},
		{Name: "comments.resolve", Fn: enabled(h.resolve)},
		{Name: "comments.unresolve", Fn: enabled(h.unresolve)},
		{Name: "comments.add_reaction", Fn: enabled(h.addReaction), Limit: perMinute},
		{Name: "comments.remove_reaction", Fn: enabled(h.removeReaction), Limit: perMinute},
		{Name: "reactions.list", Fn: h.listReactions, Paginate: true},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
	conv content.Comments
}

// enabled is the commentingEnabled middleware: the workspace must not have
// turned comments off.
func enabled(fn service.Handler) service.Handler {
	return func(r *service.Request, b api.Body) error {
		if !policy.CommentingEnabled(r.Actor) {
			return api.ValidationError("Commenting is currently disabled")
		}
		return fn(r, b)
	}
}

// findComment is Comment.findByPk with rejectOnEmpty: a missing or deleted
// comment is not found.
func findComment(app core.App, id string) (*core.Record, error) {
	rec, err := records.FindByPk(app, commentsName, id, false)
	if err == nil && rec == nil {
		return nil, api.NotFoundError()
	}
	return rec, err
}

// loadDocument is Document.findByPk with the actor's memberships followed
// by authorize(): a missing, deleted or template document is the
// authorization error Outline gives a null document.
func loadDocument(r *service.Request, app core.App, id, action string) (*policy.Document, error) {
	rec, err := documents.Find(app, id, false)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.GetBool("template") {
		return nil, api.AuthorizationError()
	}
	d, err := policy.LoadDocument(app, r.Actor, rec)
	if err != nil {
		return nil, err
	}
	if !policy.CanDocument(r.Actor, action, d) {
		return nil, api.AuthorizationError()
	}
	return d, nil
}

// authorizeComment checks the action on the comment, then the document
// action on its document, which it returns.
func authorizeComment(r *service.Request, app core.App, c *core.Record, action, documentAction string) (*policy.Document, error) {
	author, err := app.FindRecordById("users", c.GetString("createdById"))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if !policy.CanComment(r.Actor, action, c, author) {
		return nil, api.AuthorizationError()
	}
	return loadDocument(r, app, c.GetString("documentId"), documentAction)
}

// commentUsers loads the authors and resolvers of comments by id, deleted
// users included, as the Comment default scope does.
func commentUsers(app core.App, comments []*core.Record) (map[string]*core.Record, error) {
	ids := make([]string, 0, 2*len(comments))
	for _, c := range comments {
		ids = append(ids, c.GetString("createdById"), c.GetString("resolvedById"))
	}
	return present.ByID(app, "users", ids)
}

// source returns the one stored form of a document the sidecar reads:
// its content, else its state, else its text (DocumentHelper.toProsemirror).
// preferState puts the state first, as DocumentHelper.toState does.
func source(d *core.Record, preferState bool) content.DocumentSource {
	state := d.GetString("state")
	switch {
	case preferState && state != "":
		return content.DocumentSource{State: state}
	case !records.IsNull(d, "content"):
		return content.DocumentSource{Content: content.Data(d.GetString("content"))}
	case state != "":
		return content.DocumentSource{State: state}
	}
	return content.DocumentSource{Text: d.GetString("text")}
}

// anchorTexts returns the anchor text of each comment that has marks in
// its document, keyed by comment id. docs holds the comments' documents.
// The marks of each document are read once, several documents at a time.
func (h *handlers) anchorTexts(r *service.Request, comments []*core.Record, docs map[string]*core.Record) (map[string]string, error) {
	var mu sync.Mutex
	marks := make(map[string][]content.CommentMark, len(docs))
	g, ctx := errgroup.WithContext(r.Ctx)
	g.SetLimit(content.SidecarConcurrency)
	for id, d := range docs {
		g.Go(func() error {
			m, err := h.conv.CommentMarks(ctx, source(d, false))
			mu.Lock()
			marks[id] = m
			mu.Unlock()
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range comments {
		if text, ok := content.AnchorText(marks[c.GetString("documentId")], c.Id); ok {
			out[c.Id] = text
		}
	}
	return out, nil
}

// respond writes comments and their policies. anchors are the anchor texts
// to include, by comment id; page is the pagination of a list, or nil for
// one comment.
func respond(r *service.Request, comments []*core.Record, anchors map[string]string, page map[string]any) error {
	users, err := commentUsers(r.E.App, comments)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(comments))
	for i, c := range comments {
		var anchor *string
		if text, ok := anchors[c.Id]; ok {
			anchor = &text
		}
		data[i] = present.Comment(c, users, anchor)
	}
	body := map[string]any{"policies": policy.CommentPolicies(r.Actor, comments, users)}
	if page != nil {
		body["data"] = data
		body["pagination"] = page
	} else {
		body["data"] = data[0]
	}
	return api.OK(r.E, body)
}

// sidecarError reports the sidecar refusing the content as the request's
// validation error.
func sidecarError(err error) error {
	if msg, ok := content.ValidationMessage(err); ok {
		return api.ValidationError("%s", msg)
	}
	return err
}
