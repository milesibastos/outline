package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	m "github.com/pocketbase/pocketbase/migrations"
)

// Outline's stars, pins and reactions have no unique index in Postgres, so
// findOrCreateWithCtx's UniqueConstraintError fallback never fires for them
// and concurrent requests can create duplicates. The Go server reads and
// creates inside one write transaction, which already prevents that within
// one process; these indexes keep it true for any other writer.
//
// Empty relations are stored as ”, which compares equal, so a user cannot
// star the same collection twice and a team cannot pin a document to home
// twice.
//
// Each unique index starts with the columns of an existing index, which it
// replaces; the down migration restores it.
type uniqueIndex struct {
	collection, name, columns string
	replaces, replacesColumns string
}

var uniqueIndexes = []uniqueIndex{
	{"stars", "idx_stars_user_document_collection", "`userId`, `documentId`, `outlineCollectionId`",
		"stars_user_id_document_id", "`userId`, `documentId`"},
	{"pins", "idx_pins_team_collection_document", "`teamId`, `outlineCollectionId`, `documentId`",
		"pins_team_id", "`teamId`"},
	{"reactions", "idx_reactions_comment_user_emoji", "`commentId`, `userId`, `emoji`",
		"reactions_comment_id", "`commentId`"},
}

func eachUniqueIndex(app core.App, fn func(c *core.Collection, idx uniqueIndex)) error {
	for _, idx := range uniqueIndexes {
		c, err := app.FindCollectionByNameOrId(idx.collection)
		if err != nil {
			return err
		}
		fn(c, idx)
		if err := app.Save(c); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	m.Register(func(app core.App) error {
		return eachUniqueIndex(app, func(c *core.Collection, idx uniqueIndex) {
			c.RemoveIndex(idx.replaces)
			c.AddIndex(idx.name, true, idx.columns, "")
		})
	}, func(app core.App) error {
		return eachUniqueIndex(app, func(c *core.Collection, idx uniqueIndex) {
			c.RemoveIndex(idx.name)
			c.AddIndex(idx.replaces, false, idx.replacesColumns, "")
		})
	})
}
