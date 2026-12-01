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
var uniqueIndexes = map[string][2]string{
	"stars":     {"idx_stars_user_document_collection", "`userId`, `documentId`, `outlineCollectionId`"},
	"pins":      {"idx_pins_team_collection_document", "`teamId`, `outlineCollectionId`, `documentId`"},
	"reactions": {"idx_reactions_comment_user_emoji", "`commentId`, `userId`, `emoji`"},
}

func init() {
	m.Register(func(app core.App) error {
		for name, idx := range uniqueIndexes {
			c, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			c.AddIndex(idx[0], true, idx[1], "")
			if err := app.Save(c); err != nil {
				return err
			}
		}
		return nil
	}, func(app core.App) error {
		for name, idx := range uniqueIndexes {
			c, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			c.RemoveIndex(idx[0])
			if err := app.Save(c); err != nil {
				return err
			}
		}
		return nil
	})
}
