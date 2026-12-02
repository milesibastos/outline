package documents

import (
	"context"

	"github.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// SearchTitles is searchTitlesForUser as suggestions.mention calls it: the
// published (default scope), unarchived documents the actor can read whose
// title contains text (all of them when text is empty), most recently
// updated first. The query stops when ctx is done.
func SearchTitles(ctx context.Context, r *service.Request, text string, offset, limit int) ([]*policy.Document, error) {
	q := query{
		where: []dbx.Expression{dbx.HashExp{"documents.archivedAt": ""}},
		order: orderBy(documentsName, "updatedAt", "DESC"),
	}
	if text != "" {
		q.where = append(q.where, titleContains(text))
	}
	return q.findContext(ctx, r, offset, limit)
}
