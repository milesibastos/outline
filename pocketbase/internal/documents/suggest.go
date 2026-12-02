package documents

import (
	"github.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// SearchTitles is searchTitlesForUser as suggestions.mention calls it: the
// published, unarchived documents the actor can read whose title contains
// text (all of them when text is empty), most recently updated first.
func SearchTitles(r *service.Request, text string, offset, limit int) ([]*policy.Document, error) {
	q := query{
		includeDrafts: true,
		where:         []dbx.Expression{listable, isPublished, dbx.HashExp{"documents.archivedAt": ""}},
		order:         orderBy(documentsName, "updatedAt", "DESC"),
	}
	if text != "" {
		q.where = append(q.where, titleContains(text))
	}
	return q.find(r, offset, limit)
}
