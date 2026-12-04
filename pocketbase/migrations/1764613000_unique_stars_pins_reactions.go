package migrations

import (
	"fmt"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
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

// dropDuplicates deletes every row but the first of each group of rows that
// the unique index would refuse, so that creating it cannot fail on data
// written before this migration, such as Outline's.
func dropDuplicates(app core.App, idx uniqueIndex) error {
	_, err := app.NonconcurrentDB().NewQuery(fmt.Sprintf(
		"DELETE FROM {{%[1]s}} WHERE [[rowid]] NOT IN (SELECT MIN([[rowid]]) FROM {{%[1]s}} GROUP BY %[2]s)",
		idx.collection, idx.columns,
	)).Execute()
	return err
}

func init() {
	m.Register(func(app core.App) error {
		for _, idx := range uniqueIndexes {
			if err := dropDuplicates(app, idx); err != nil {
				return err
			}
		}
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
