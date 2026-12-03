package realtime

import (
	"context"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
)

// The presenters below are the Node presenters the live updates need. Some
// adapt records to the present package's ports; the others have no Go port
// yet. Each matches the file named in its comment; move it to the present
// package when that model's API is ported, and call it from there.

// presentStar is present.Star for a stars record.
func presentStar(s *core.Record) map[string]any {
	return present.Star(&repo.Star{
		ID: s.Id, UserID: s.GetString("userId"), DocumentID: s.GetString("documentId"),
		CollectionID: s.GetString("outlineCollectionId"), Index: s.GetString("index"),
		CreatedAt: s.GetDateTime("createdAt").Time(), UpdatedAt: s.GetDateTime("updatedAt").Time(),
	})
}

// presentPin is present.Pin for a pins record.
func presentPin(p *core.Record) map[string]any {
	return present.Pin(&repo.Pin{
		ID: p.Id, DocumentID: p.GetString("documentId"), CollectionID: p.GetString("outlineCollectionId"),
		TeamID: p.GetString("teamId"), CreatedByID: p.GetString("createdById"), Index: p.GetString("index"),
		CreatedAt: p.GetDateTime("createdAt").Time(), UpdatedAt: p.GetDateTime("updatedAt").Time(),
	})
}

// presentSubscription is server/presenters/subscription.ts.
func presentSubscription(s *core.Record) map[string]any {
	return map[string]any{
		"id":           s.Id,
		"userId":       s.GetString("userId"),
		"documentId":   present.Nullable(s.GetString("documentId")),
		"collectionId": present.Nullable(s.GetString("outlineCollectionId")),
		"event":        s.GetString("event"),
		"createdAt":    present.Time(s.GetDateTime("createdAt")),
		"updatedAt":    present.Time(s.GetDateTime("updatedAt")),
	}
}

// findUser returns a user by id, or nil.
func findUser(app core.App, id string) *core.Record {
	if id == "" {
		return nil
	}
	u, _ := app.FindRecordById("users", id)
	return u
}

// presentImport is server/presenters/import.ts.
func presentImport(app core.App, imp *core.Record) map[string]any {
	return map[string]any{
		"id":            imp.Id,
		"name":          imp.GetString("name"),
		"service":       imp.GetString("service"),
		"state":         imp.GetString("state"),
		"documentCount": imp.GetInt("documentCount"),
		"collectionId":  present.Nullable(imp.GetString("outlineCollectionId")),
		"documentId":    present.Nullable(imp.GetString("documentId")),
		"error":         present.Nullable(imp.GetString("error")),
		"createdBy":     present.User(findUser(app, imp.GetString("createdById"))),
		"createdById":   imp.GetString("createdById"),
		"createdAt":     present.Time(imp.GetDateTime("createdAt")),
		"updatedAt":     present.Time(imp.GetDateTime("updatedAt")),
	}
}

// presentNotification is server/presenters/notification.ts, with the
// associations the Notification model loads by default.
func (p *Processor) presentNotification(ctx context.Context, app core.App, n *core.Record) (map[string]any, error) {
	out := map[string]any{
		"id":              n.Id,
		"viewedAt":        present.Time(n.GetDateTime("viewedAt")),
		"accessRequestId": present.Nullable(n.GetString("accessRequestId")),
		"archivedAt":      present.Time(n.GetDateTime("archivedAt")),
		"createdAt":       present.Time(n.GetDateTime("createdAt")),
		"event":           n.GetString("event"),
		"userId":          n.GetString("userId"),
		"actorId":         present.Nullable(n.GetString("actorId")),
		"commentId":       present.Nullable(n.GetString("commentId")),
		"documentId":      present.Nullable(n.GetString("documentId")),
		"revisionId":      present.Nullable(n.GetString("revisionId")),
		"collectionId":    present.Nullable(n.GetString("outlineCollectionId")),
		"groupId":         present.Nullable(n.GetString("groupId")),
		"fileOperationId": present.Nullable(n.GetString("fileOperationId")),
		"data":            present.JSON(n, "data"),
	}
	if id := n.GetString("accessRequestId"); id != "" {
		if r, err := app.FindRecordById("access_requests", id); err == nil {
			out["accessRequestStatus"] = r.GetString("status")
		}
	}
	if u := findUser(app, n.GetString("actorId")); u != nil {
		out["actor"] = present.User(u)
	}
	if id := n.GetString("commentId"); id != "" {
		if c, err := app.FindRecordById("comments", id); err == nil {
			if out["comment"], err = present.CommentRecord(app, c); err != nil {
				return nil, err
			}
		}
	}
	if id := n.GetString("documentId"); id != "" {
		if d, err := activeDocument(app, id); err == nil {
			if out["document"], err = p.presentDocument(ctx, app, d); err != nil {
				return nil, err
			}
		}
	}
	if id := n.GetString("groupId"); id != "" {
		if g, err := app.FindRecordById("groups", id); err == nil {
			groups, err := present.Groups(app, []*core.Record{g})
			if err != nil {
				return nil, err
			}
			out["group"] = groups[0]
		}
	}
	if id := n.GetString("fileOperationId"); id != "" {
		if op, err := app.FindRecordById("file_operations", id); err == nil {
			out["fileOperation"] = present.FileOperationRecord(app, op)
		}
	}
	return out, nil
}
